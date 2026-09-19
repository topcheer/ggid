// Package httpserver — Tenant API usage query endpoint.
// Returns aggregated usage metrics per tenant for Console dashboards.
package httpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// UsageSummary represents aggregated API usage for a tenant.
type UsageSummary struct {
	TenantID      string          `json:"tenant_id"`
	TotalRequests int64           `json:"total_requests"`
	TotalErrors   int64           `json:"total_errors"`
	AvgLatencyMs  float64         `json:"avg_latency_ms"`
	TopEndpoints  []EndpointUsage `json:"top_endpoints,omitempty"`
}

// EndpointUsage shows per-endpoint breakdown.
type EndpointUsage struct {
	Path       string  `json:"path"`
	Method     string  `json:"method"`
	Requests   int64   `json:"requests"`
	Errors     int64   `json:"errors"`
	AvgLatency float64 `json:"avg_latency_ms"`
}

// In-memory usage store (production would use PG).
// The gateway flushes batches here via POST /api/v1/audit/usage.
var (
	usageStore = newUsageStore()
)

type usageStoreType struct {
	// (#146 R59) mu guards records: helm prod runs 3 gateway replicas,
	// each flushing POSTs concurrently - the unlocked append raced and
	// the GET fallback iterated mid-mutation (mirrors evidenceMu).
	mu      sync.RWMutex
	records []UsageRecord
	maxSize int
}

type UsageRecord struct {
	TenantID  string    `json:"tenant_id"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Status    int       `json:"status"`
	Duration  float64   `json:"duration_ms"`
	Timestamp time.Time `json:"timestamp"`
}

func newUsageStore() *usageStoreType {
	return &usageStoreType{maxSize: 100000}
}

func (s *usageStoreType) Add(batch []UsageRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, batch...)
	// Trim if too large (ring buffer behavior)
	if len(s.records) > s.maxSize {
		s.records = s.records[len(s.records)-s.maxSize:]
	}
}

// snapshotFiltered returns a copy of only the records matching the tenant
// filter and cutoff (#590 R30): the old snapshot() copied up to maxSize
// (100000) records wholesale under RLock - a tens-of-MB copy per GET that
// also blocked ingest Add() in exactly the degraded mode it serves.
func (s *usageStoreType) snapshotFiltered(tenantID string, cutoff time.Time) []UsageRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]UsageRecord, 0, len(s.records)/8+1)
	for _, rec := range s.records {
		if rec.Timestamp.Before(cutoff) {
			continue
		}
		if tenantID != "" && rec.TenantID != tenantID {
			continue
		}
		out = append(out, rec)
	}
	return out
}

// handleUsageIngest handles POST /api/v1/audit/usage from gateway.
// Writes to both in-memory store (for fallback queries) and PostgreSQL
// api_usage_log table (for persistent metering queries).
func (s *HTTPServer) handleUsageIngest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload struct {
		Events []UsageRecord `json:"events"`
		Type   string        `json:"type"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		// (#161 R65) envelope unification: this route used to mix
		// http.Error text (here), a bare headerless 503 (below), and
		// writeJSONError JSON on the dispatch path.
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	// (#506 R293) the 1MB body cap alone allowed a minimal-JSON payload of
	// ~10k+ events into one SendBatch; mirror the #494/R282 org twin's
	// 1000-event cap (the gateway aggregator batches far below this).
	if len(payload.Events) > 1000 {
		writeJSONError(w, http.StatusBadRequest, "too many events (max 1000)")
		return
	}

	// Keep in-memory store for backward compatibility.
	usageStore.Add(payload.Events)

	// Persist to PostgreSQL api_usage_log table.
	if s.pool != nil && len(payload.Events) > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()

		// (#146 R59) single pgx.Batch round-trip instead of up to 500
		// sequential Execs (10s shared ctx; a slow DB silently killed
		// the remainder) - and failures now 503 + log so the gateway
		// can re-buffer instead of the batch vanishing behind a 202.
		batch := &pgx.Batch{}
		for _, rec := range payload.Events {
			// (#467 R261) row hygiene: the only caller is the gateway
			// metering aggregator (internal-auth wrapped), but validate
			// anyway - tenant comes as a body string and Duration as
			// float64; a gateway bug or a misconfigured InternalAuth
			// should not poison the metering table.
			tid, terr := uuid.Parse(rec.TenantID)
			if terr != nil {
				slog.Warn("usage ingest: skipping row with invalid tenant_id", "tenant_id", rec.TenantID)
				continue
			}
			latency := rec.Duration
			if latency < 0 || latency > 3.6e6 { // clamp to [0, 1h] ms
				latency = 3.6e6
			}
			batch.Queue(`INSERT INTO api_usage_log (tenant_id, method, path, status_code, latency_ms)
				VALUES ($1, $2, $3, $4, $5)`,
				tid, rec.Method, rec.Path, rec.Status, int(latency))
		}
		if err := s.pool.SendBatch(ctx, batch).Close(); err != nil {
			slog.Error("usage ingest batch failed", "error", err, "events", len(payload.Events))
			writeJSONError(w, http.StatusServiceUnavailable, "usage persistence unavailable")
			return
		}
	}

	w.WriteHeader(http.StatusAccepted)
}

// handleUsageQuery handles GET /api/v1/audit/usage?tenant_id=xxx&days=30
// Queries from the api_usage_log table (populated by gateway metering middleware).
func (s *HTTPServer) handleUsageQuery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// SECURITY (R194): Validate tenant from header, not query param.
	tenantUUID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	tenantID := tenantUUID.String()
	daysStr := r.URL.Query().Get("days")
	if daysStr == "" {
		daysStr = "30"
	}
	days, err := strconv.Atoi(daysStr)
	if err != nil || days <= 0 || days > 365 {
		days = 30
	}

	result := make(map[string]interface{})
	result["days"] = days

	// If pool is available, query from PostgreSQL api_usage_log table.
	if s.pool != nil {
		cutoff := time.Now().AddDate(0, 0, -days)

		if tenantID != "" {
			// Single tenant — include endpoint breakdown.
			query := `
				SELECT path, method, COUNT(*) AS requests,
				       COUNT(*) FILTER (WHERE status_code >= 500) AS errors,
				       COALESCE(AVG(latency_ms), 0) AS avg_lat
				FROM api_usage_log
				WHERE tenant_id = $1 AND created_at >= $2
				GROUP BY path, method
				ORDER BY requests DESC
				LIMIT 50`
			rows, qErr := s.pool.Query(r.Context(), query, tenantID, cutoff)
			if qErr != nil {
				// (#161 R65) a failed query used to fall through to the
				// in-memory ring buffer (stale, single-replica) as 200.
				slog.Error("usage tenant query failed", "error", qErr)
				writeJSONError(w, http.StatusServiceUnavailable, "usage query unavailable")
				return
			}
			{
				defer rows.Close()
				var endpoints []EndpointUsage
				var totalReq, totalErr int64
				var sumLat float64
				var latCount int64
				for rows.Next() {
					var eu EndpointUsage
					if err := rows.Scan(&eu.Path, &eu.Method, &eu.Requests, &eu.Errors, &eu.AvgLatency); err != nil {
						// (#161 R65) silently dropped rows undercounted the stats.
						slog.Warn("usage endpoint row scan failed", "error", err)
						continue
					}
					endpoints = append(endpoints, eu)
					totalReq += eu.Requests
					totalErr += eu.Errors
					sumLat += eu.AvgLatency * float64(eu.Requests)
					latCount += eu.Requests
				}
				if err := rows.Err(); err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to query usage") // (#172 R69)
					return
				}
				summary := &UsageSummary{
					TenantID:      tenantID,
					TotalRequests: totalReq,
					TotalErrors:   totalErr,
					TopEndpoints:  endpoints,
				}
				if latCount > 0 {
					summary.AvgLatencyMs = sumLat / float64(latCount)
				}
				result["tenant"] = summary
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(result)
				return
			}
		} else {
			// All tenants — summary list.
			query := `
				SELECT tenant_id,
				       COUNT(*) AS total,
				       COUNT(*) FILTER (WHERE status_code >= 500) AS errors,
				       COALESCE(AVG(latency_ms), 0) AS avg_lat
				FROM api_usage_log
				WHERE created_at >= $1
				GROUP BY tenant_id
				ORDER BY total DESC`
			rows, qErr := s.pool.Query(r.Context(), query, cutoff)
			if qErr != nil {
				slog.Error("usage all-tenants query failed", "error", qErr)
				writeJSONError(w, http.StatusServiceUnavailable, "usage query unavailable")
				return
			}
			{
				defer rows.Close()
				var summaries []UsageSummary
				for rows.Next() {
					var us UsageSummary
					if err := rows.Scan(&us.TenantID, &us.TotalRequests, &us.TotalErrors, &us.AvgLatencyMs); err != nil {
						// (#161 R65) silently dropped rows undercounted the stats.
						slog.Warn("usage tenant summary row scan failed", "error", err)
						continue
					}
					if us.TenantID == "" {
						us.TenantID = "(anonymous)"
					}
					summaries = append(summaries, us)
				}
				if err := rows.Err(); err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to query usage") // (#172 R69)
					return
				}
				result["tenants"] = summaries
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(result)
				return
			}
		}
	}

	// Fallback: query in-memory store if pool unavailable.
	cutoff := time.Now().AddDate(0, 0, -days)
	type aggKey struct {
		tenant, path, method string
	}
	aggregates := make(map[aggKey]*EndpointUsage)
	tenantCounts := make(map[string]*UsageSummary)

	for _, rec := range usageStore.snapshotFiltered(tenantID, cutoff) {

		key := aggKey{rec.TenantID, rec.Path, rec.Method}
		if _, ok := aggregates[key]; !ok {
			aggregates[key] = &EndpointUsage{Path: rec.Path, Method: rec.Method}
		}
		aggregates[key].Requests++
		if rec.Status >= 500 {
			aggregates[key].Errors++
		}
		aggregates[key].AvgLatency = (aggregates[key].AvgLatency*float64(aggregates[key].Requests-1) + rec.Duration) / float64(aggregates[key].Requests)

		if _, ok := tenantCounts[rec.TenantID]; !ok {
			tenantCounts[rec.TenantID] = &UsageSummary{TenantID: rec.TenantID}
		}
		tc := tenantCounts[rec.TenantID]
		tc.TotalRequests++
		if rec.Status >= 500 {
			tc.TotalErrors++
		}
		tc.AvgLatencyMs = (tc.AvgLatencyMs*float64(tc.TotalRequests-1) + rec.Duration) / float64(tc.TotalRequests)
	}

	if tenantID != "" {
		summary := tenantCounts[tenantID]
		if summary == nil {
			summary = &UsageSummary{TenantID: tenantID}
		}
		for _, a := range aggregates {
			if a != nil {
				summary.TopEndpoints = append(summary.TopEndpoints, *a)
			}
		}
		result["tenant"] = summary
	} else {
		summaries := make([]UsageSummary, 0, len(tenantCounts))
		for _, tc := range tenantCounts {
			summaries = append(summaries, *tc)
		}
		result["tenants"] = summaries
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// handleUsageDispatch routes GET to query and POST to ingest.
func (s *HTTPServer) handleUsageDispatch(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleUsageQuery(w, r)
	case http.MethodPost:
		s.handleUsageIngest(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// cleanupOldUsage enforces api_usage_log retention (#923 R46): migration 048
// promised "retain 30 days (audit service retention job handles deletion)"
// but no DELETE was ever wired, so the table (written once per authenticated
// gateway request) grew unbounded — 100 rps ≈ 8.6M rows/day → 3.15B+/year —
// dragging the (tenant_id, created_at DESC) index and every dashboard
// aggregation with it. Called from the same retention tick as
// CleanupOldEvents; rows have no hash chain so a plain cutoff DELETE is safe.
func (s *HTTPServer) cleanupOldUsage(ctx context.Context, retentionDays int) (int64, error) {
	if s.pool == nil {
		return 0, nil // in-memory mode (tests / pool-less deployments)
	}
	if retentionDays <= 0 {
		retentionDays = 30
	}
	before := time.Now().UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	ct, err := s.pool.Exec(ctx,
		`DELETE FROM api_usage_log WHERE created_at < $1`, before)
	if err != nil {
		return 0, err
	}
	return ct.RowsAffected(), nil
}
