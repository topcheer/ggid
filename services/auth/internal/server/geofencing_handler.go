package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"log/slog"
)

// (#140 R57) ISO-3166 alpha-2 country codes and conservative region
// codes, applied case-normalized at rule create.
var (
	countryRE = regexp.MustCompile(`^[A-Z]{2}$`)
	regionRE  = regexp.MustCompile(`^[A-Z0-9-]{2,10}$`)
)

// geofenceRule defines geographic access restrictions for a tenant.
type geofenceRule struct {
	ID               string   `json:"id"`
	TenantID         string   `json:"tenant_id"`
	Name             string   `json:"name"`
	AllowedCountries []string `json:"allowed_countries"`
	DeniedRegions    []string `json:"denied_regions"`
	Action           string   `json:"action"` // allow, deny, mfa
	Priority         int      `json:"priority"`
	Enabled          bool     `json:"enabled"`
	CreatedAt        string   `json:"created_at"`
}

var geofenceStore = struct {
	sync.RWMutex
	rules map[string]*geofenceRule
}{rules: make(map[string]*geofenceRule)}

// tenantFromRequest extracts the tenant ID with the claims-first order
// (#136 R56). It previously resolved HEADER-FIRST - the only resolver in
// the codebase that let a client-supplied X-Tenant-Id override the
// authenticated context tenant. The gateway strips and re-sets that
// header from verified claims on both proxy directors, so context-first
// is authoritative; the header remains only as a fallback for non-gateway
// callers, and a header that MISMATCHES the verified context tenant is
// rejected rather than silently preferred.
func tenantFromRequest(r *http.Request) string {
	ctxTenant := ""
	if v := r.Context().Value("tenant_id"); v != nil {
		if s, ok := v.(string); ok && s != "" {
			ctxTenant = s
		}
	}
	hdrTenant := r.Header.Get("X-Tenant-Id")
	if ctxTenant != "" {
		if hdrTenant != "" && hdrTenant != ctxTenant {
			// mismatch: refuse to guess which is authoritative
			return ""
		}
		return ctxTenant
	}
	if _, err := uuid.Parse(hdrTenant); err != nil {
		return ""
	}
	return hdrTenant
}

// POST /api/v1/auth/geofencing — create a geofence rule (tenant-bound)
// GET  /api/v1/auth/geofencing — list rules for the requesting tenant
// DELETE /api/v1/auth/geofencing?id=xxx — delete a rule
// POST /api/v1/auth/geofencing?action=check — check a login against rules
func (h *Handler) handleGeofencing(w http.ResponseWriter, r *http.Request) {
	tenantID := tenantFromRequest(r)
	if tenantID == "" {
		writeError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	// Ensure DB table exists on first call (lazy init, once per process).
	// (#140 R57) pass the pool so the one-time load can actually read
	// geofence_rules (was a no-op - rules never survived restarts).
	if err := ensureGeofenceTable(r.Context(), h.pool); err != nil {
		// (#376 R180) fail closed: deciding geo policy against an empty
		// store (first-load failed) silently allows everything.
		writeError(w, http.StatusServiceUnavailable, "geofence store unavailable")
		return
	}

	switch r.Method {
	case http.MethodGet:
		geofenceStore.RLock()
		rules := []*geofenceRule{}
		for _, gr := range geofenceStore.rules {
			if gr.TenantID == tenantID {
				rules = append(rules, gr)
			}
		}
		geofenceStore.RUnlock()

		// Sort by priority descending.
		sort.Slice(rules, func(i, j int) bool {
			return rules[i].Priority > rules[j].Priority
		})

		writeJSON(w, http.StatusOK, map[string]any{
			"rules":     rules,
			"total":     len(rules),
			"tenant_id": tenantID,
		})

	case http.MethodDelete:
		ruleID := r.URL.Query().Get("id")
		if ruleID == "" {
			writeError(w, http.StatusBadRequest, "missing rule id")
			return
		}
		// (#502 R289) memory was deleted FIRST and the DB error discarded -
		// the row survived in DB and the rule resurrected on restart.
		// Order is now DB-first; memory only follows a successful delete.
		dbDeleteOK := true
		if h.pool != nil {
			_, derr := h.pool.Exec(r.Context(),
				"DELETE FROM geofence_rules WHERE id = $1 AND tenant_id = $2",
				ruleID, tenantID)
			if derr != nil {
				slog.Error("geofence delete: DB failed - keeping in-memory rule consistent", "error", derr)
				dbDeleteOK = false
			}
		}
		if dbDeleteOK {
			geofenceStore.Lock()
			rule, exists := geofenceStore.rules[ruleID]
			if exists && rule.TenantID == tenantID {
				delete(geofenceStore.rules, ruleID)
			}
			geofenceStore.Unlock()
		} else {
			writeError(w, http.StatusInternalServerError, "failed to delete geofence rule")
			return
		}

		w.WriteHeader(http.StatusNoContent)

	case http.MethodPost:
		// Check if this is a /check action
		if r.URL.Query().Get("action") == "check" {
			h.checkGeofence(w, r)
			return
		}

		var req struct {
			Name             string   `json:"name"`
			AllowedCountries []string `json:"allowed_countries"`
			DeniedRegions    []string `json:"denied_regions"`
			Action           string   `json:"action"`
			Priority         int      `json:"priority"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.Name == "" {
			req.Name = "unnamed-rule"
		}
		// (#sa-49 R44) name was the only unvalidated field in this handler
		// (priority/country/region all capped above): a ~1MB name flowed into
		// the unbounded TEXT column, the in-memory store, and every check
		// response's matched_rule echo.
		if len(req.Name) > 200 {
			writeError(w, http.StatusBadRequest, "name too long (max 200 chars)")
			return
		}
		// (#140 R57) rule fields were stored verbatim: case-sensitive
		// matching made a 'us' rule never fire against login country
		// 'US' (silent deny/require_mfa), and arrays had no caps.
		if req.Priority < 0 || req.Priority > 1000 {
			writeError(w, http.StatusBadRequest, "priority must be 0-1000")
			return
		}
		if len(req.AllowedCountries) > 50 || len(req.DeniedRegions) > 50 {
			writeError(w, http.StatusBadRequest, "too many entries (max 50 per list)")
			return
		}
		norm := func(in []string, kind string) ([]string, bool) {
			out := make([]string, 0, len(in))
			for _, e := range in {
				e = strings.ToUpper(strings.TrimSpace(e))
				if kind == "country" {
					if !countryRE.MatchString(e) {
						return nil, false
					}
				} else if !regionRE.MatchString(e) {
					return nil, false
				}
				out = append(out, e)
			}
			return out, true
		}
		var ok bool
		if rule := req.AllowedCountries; rule != nil {
			if req.AllowedCountries, ok = norm(rule, "country"); !ok {
				writeError(w, http.StatusBadRequest, "allowed_countries must be ISO-3166 alpha-2 codes")
				return
			}
		}
		if rule := req.DeniedRegions; rule != nil {
			if req.DeniedRegions, ok = norm(rule, "region"); !ok {
				writeError(w, http.StatusBadRequest, "denied_regions entries must be 2-10 chars (A-Z, 0-9, -)")
				return
			}
		}

		validActions := map[string]bool{"allow": true, "deny": true, "mfa": true}
		if !validActions[req.Action] {
			req.Action = "deny" // default to deny for safety
		}

		rule := &geofenceRule{
			ID:               uuid.New().String(),
			TenantID:         tenantID,
			Name:             req.Name,
			AllowedCountries: req.AllowedCountries,
			DeniedRegions:    req.DeniedRegions,
			Action:           req.Action,
			Priority:         req.Priority,
			Enabled:          true,
			CreatedAt:        time.Now().UTC().Format(time.RFC3339),
		}

		// Persist to DB.
		if h.pool != nil {
			_, err := h.pool.Exec(r.Context(), `
				INSERT INTO geofence_rules (id, tenant_id, name, allowed_countries, denied_regions, action, priority, enabled, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
				ON CONFLICT (id) DO NOTHING`,
				rule.ID, rule.TenantID, rule.Name,
				req.AllowedCountries, req.DeniedRegions,
				rule.Action, rule.Priority, rule.Enabled, time.Now().UTC())
			if err != nil {
				// (#140 R57) a rule that failed to persist used to be
				// added to memory anyway and 201'd - it silently
				// vanished on the next restart (or DB blip). Fail loud.
				writeError(w, http.StatusInternalServerError, "failed to persist rule")
				return
			}
		}

		geofenceStore.Lock()
		geofenceStore.rules[rule.ID] = rule
		geofenceStore.Unlock()

		writeJSON(w, http.StatusCreated, rule)
	}
}

func (h *Handler) checkGeofence(w http.ResponseWriter, r *http.Request) {
	tenantID := tenantFromRequest(r)
	if tenantID == "" {
		// (#136) empty/mismatched tenant must not fall through to an
		// empty ruleset lookup - that evaluated as "no rules = allow".
		writeError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	var req struct {
		Country string `json:"country"`
		Region  string `json:"region"`
		IP      string `json:"ip"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	geofenceStore.RLock()
	defer geofenceStore.RUnlock()

	decision := "allow"
	matchedRule := ""
	var triggeredBy *geofenceRule

	// Only check rules for this tenant.
	for _, rule := range geofenceStore.rules {
		if !rule.Enabled || rule.TenantID != tenantID {
			continue
		}
		// Check denied regions first
		for _, region := range rule.DeniedRegions {
			if region == req.Region || region == req.Country {
				if rule.Action == "deny" {
					decision = "deny"
				} else if rule.Action == "mfa" {
					decision = "require_mfa"
				}
				matchedRule = rule.Name
				triggeredBy = rule
				goto done
			}
		}
		// Check allowed countries
		if len(rule.AllowedCountries) > 0 {
			allowed := false
			for _, c := range rule.AllowedCountries {
				if c == req.Country {
					allowed = true
					break
				}
			}
			if !allowed {
				if rule.Action == "deny" {
					decision = "deny"
				} else {
					decision = "require_mfa"
				}
				matchedRule = rule.Name
				triggeredBy = rule
				goto done
			}
		}
	}
done:

	result := map[string]any{
		"tenant_id":    tenantID,
		"country":      req.Country,
		"region":       req.Region,
		"ip":           req.IP,
		"decision":     decision,
		"matched_rule": matchedRule,
		"checked_at":   time.Now().UTC().Format(time.RFC3339),
	}
	if triggeredBy != nil {
		result["rule_action"] = triggeredBy.Action
	}

	writeJSON(w, http.StatusOK, result)
}

var (
	geofenceLoadMu sync.Mutex
	geofenceLoaded bool
)

// (#140 R57) the in-memory store was NEVER loaded from geofence_rules -
// every rule vanished on restart regardless of INSERT success; the DB
// write was decorative. Load once per process on first use.
//
// (#376 R180) sync.Once was the wrong tool: the FIRST transient DB error
// consumed the token with a bare unlogged return, leaving the store empty
// and checkGeofence fail-open (no rules = allow) for the entire process
// lifetime - one DB blip at startup silently disabled every geo policy.
// Now: the load is retried on failure (next request re-attempts), errors
// are logged loudly, a partial rows.Err() batch is DISCARDED (not merged
// - merging dropped some tenants' deny rules), and callers get an error
// so they can 503 instead of deciding against an empty ruleset.
// (#683 R64) singleflight + failure backoff: the old shape held
// geofenceLoadMu across the full-table scan on EVERY cold/failed load, so
// under a persistent DB outage each concurrent geofence request serialized
// on the mutex and re-ran the scan (lock-held IO -> request-queue stall,
// #376 R180 family's unfixed face). Now: a single loader at a time, others
// wait and reuse its result; a failed load backs off 5s before another
// attempt so a retry storm cannot hammer the DB through this lock.

var (
	geofenceScanMu      sync.Mutex
	geofenceLastAttempt time.Time
)

func ensureGeofenceTable(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return nil
	}
	geofenceLoadMu.Lock()
	if geofenceLoaded {
		geofenceLoadMu.Unlock()
		return nil
	}
	// (#683 R64) backoff window: a recent failure makes callers fail fast
	// instead of piling onto another full scan.
	if !geofenceLastAttempt.IsZero() && time.Since(geofenceLastAttempt) < 5*time.Second {
		geofenceLoadMu.Unlock()
		return fmt.Errorf("geofence load: backing off after recent failure")
	}
	geofenceLastAttempt = time.Now()
	geofenceLoadMu.Unlock()

	// One loader at a time across the scan itself.
	geofenceScanMu.Lock()
	defer geofenceScanMu.Unlock()
	if geofenceLoaded { // double-check: a concurrent loader may have won
		return nil
	}
	rows, err := pool.Query(ctx, `
		SELECT id, tenant_id, name, allowed_countries, denied_regions, action, priority, enabled, created_at
		FROM geofence_rules`)
	if err != nil {
		log.Printf("geofence rules load failed (will retry after backoff): %v", err)
		return fmt.Errorf("geofence load: %w", err)
	}
	defer rows.Close()
	loaded := map[string]*geofenceRule{}
	for rows.Next() {
		var r geofenceRule
		var createdAt time.Time
		if err := rows.Scan(&r.ID, &r.TenantID, &r.Name, &r.AllowedCountries,
			&r.DeniedRegions, &r.Action, &r.Priority, &r.Enabled, &createdAt); err != nil {
			continue
		}
		r.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		loaded[r.ID] = &r
	}
	if err := rows.Err(); err != nil {
		// (#376 R180) partial rulesets are dangerous: the missing subset's
		// deny rules would silently not apply. Discard and retry later.
		log.Printf("geofence rules load: rows error (partial batch discarded): %v", err) // (#172 R69)
		return fmt.Errorf("geofence load rows: %w", err)
	}
	geofenceStore.Lock()
	for id, r := range loaded {
		if _, exists := geofenceStore.rules[id]; !exists {
			geofenceStore.rules[id] = r
		}
	}
	geofenceStore.Unlock()
	geofenceLoaded = true
	return nil
}

// Suppress unused import warning for fmt (used in error formatting elsewhere).
var _ = fmt.Sprintf
