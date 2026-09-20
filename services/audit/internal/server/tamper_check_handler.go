package httpserver

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

type TamperIssue struct {
	Type        string `json:"type"` // hash_chain_break, chain_link_break, gap_detected, timestamp_anomaly
	Description string `json:"description"`
	EventID     string `json:"event_id,omitempty"`
	Severity    string `json:"severity"`
}

// auditChainRow is one audit_events row as needed for chain verification.
type auditChainRow struct {
	event       domain.AuditEvent
	piiRedacted bool
}

// GET /api/v1/audit/tamper-check?tenant_id=<uuid>&limit=<n>
// Performs real hash-chain verification over stored audit events:
//  1. content integrity — recompute each event's HMAC hash from stored fields
//  2. chain linkage — each event's prev_hash must equal the prior event's hash
//  3. gap detection — events without a hash (legacy/pre-chain) are counted
//  4. timestamp anomaly — out-of-order created_at in chain order
//
// Critical findings trigger a tamper alert (audit_incidents + error log).
func (s *HTTPServer) handleTamperCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.pool == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database not available")
		return
	}

	limit := 5000
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 50000 {
			limit = n
		}
	}

	// SECURITY: Require explicit tenant scope. Only platform:admin can query
	// across tenants; non-admin callers without a tenant_id are rejected.
	scopes := r.Header.Get("X-Scopes")
	isPlatformAdmin := false
	for _, sc := range strings.Split(scopes, ",") {
		if strings.TrimSpace(sc) == "platform:admin" {
			isPlatformAdmin = true
			break
		}
	}
	// (#61 R30) Caller's own tenant per the gateway-injected X-Tenant-ID
	// (client-supplied copies are stripped and re-derived from the JWT).
	var callerTenant uuid.UUID
	hasCallerTenant := false
	if ts := r.Header.Get("X-Tenant-ID"); ts != "" {
		if id, err := uuid.Parse(ts); err == nil {
			callerTenant = id
			hasCallerTenant = true
		}
	}
	var tenantIDs []uuid.UUID
	if ts := r.URL.Query().Get("tenant_id"); ts != "" {
		id, err := uuid.Parse(ts)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid tenant_id")
			return
		}
		// (#61 R30) An attacker-supplied tenant_id used to take precedence
		// over the caller's tenant unchecked - cross-tenant chain reads.
		if !isPlatformAdmin && (!hasCallerTenant || id != callerTenant) {
			writeJSONError(w, http.StatusForbidden, "tenant_id does not match caller tenant")
			return
		}
		tenantIDs = append(tenantIDs, id)
	} else if hasCallerTenant {
		tenantIDs = append(tenantIDs, callerTenant)
	}
	if len(tenantIDs) == 0 {
		// isPlatformAdmin computed above (#61 R30).
		if !isPlatformAdmin {
			writeJSONError(w, http.StatusForbidden, "tenant_id is required for non-platform-admin users")
			return
		}
		rows, err := s.pool.Query(r.Context(),
			`SELECT DISTINCT tenant_id FROM audit_events WHERE hash IS NOT NULL AND hash != '' LIMIT 50`)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to list tenants")
			return
		}
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err == nil {
				tenantIDs = append(tenantIDs, id)
			} else {
				// (#867 R67) a swallowed tenant row = a tenant silently skipped
				// by the tamper check (false "verified").
				rows.Close()
				writeJSONError(w, http.StatusInternalServerError, "failed to scan tenant list")
				return
			}
		}
		if err := rows.Err(); err != nil {
			// (#867 R67) a truncated tenant list checked fewer tenants than
			// exist and still answered "pass".
			rows.Close()
			writeJSONError(w, http.StatusInternalServerError, "failed to iterate tenant list")
			return
		}
		rows.Close()
	}

	issues := []TamperIssue{}
	totalVerified, unhashed, redacted := 0, 0, 0
	// (#983 R67) coverage accounting: checked = tenants actually verified,
	// skipped = load failures + budget-capped tenants never attempted. The
	// response previously reported tenants_checked = len(tenantIDs) even when
	// tenants were skipped, and is_clean was vacuously true over survivors.
	checked, skipped := 0, 0
	// (#590 R30) cumulative row budget: per-tenant limit x up to 50 tenants
	// previously allowed one synchronous request to load and HMAC-recompute
	// up to 2.5M rows. The budget caps TOTAL rows across tenants.
	budget := limit

	for _, tenantID := range tenantIDs {
		if budget <= 0 {
			skipped++
			continue
		}
		evs, err := s.loadChainEvents(r, tenantID, limit)
		if err != nil {
			slog.Error("tamper-check: load events failed", "tenant", tenantID, "error", err)
			skipped++
			continue
		}
		checked++
		budget -= len(evs)
		v, u, rd, tenantIssues := verifyEventChain(evs)
		totalVerified += v
		unhashed += u
		redacted += rd
		issues = append(issues, tenantIssues...)
	}

	critical := 0
	for _, i := range issues {
		if i.Severity == "critical" {
			critical++
		}
	}
	// (#983 R67) fail-closed verdict: an integrity attestation must not
	// claim clean for tenants it could not verify (load failure or budget cap).
	degraded := skipped > 0
	isClean := critical == 0 && !degraded
	alertTriggered := false
	incidentRecorded := critical == 0 && !degraded // vacuously true: nothing to record when clean

	// Tamper detection alerting: record an incident on critical findings.
	// (#983 R67) gated on critical>0, not !isClean: a degraded (skipped-tenant)
	// run is NOT tamper evidence and must not raise a tamper incident.
	if critical > 0 {
		alertTriggered = true
		slog.Error("AUDIT TAMPER DETECTED",
			"critical_issues", critical,
			"tenants_checked", len(tenantIDs),
			"events_verified", totalVerified,
		)
		// (#sa-199 R268) Incident-persist failure must surface in the verdict:
		// alert_triggered alone would claim the SOC incident exists while the
		// row was never written.
		if err := s.recordTamperIncident(r, issues, totalVerified); err != nil {
			slog.Error("failed to persist tamper incident", "error", err)
		} else {
			incidentRecorded = true
		}
	}

	if degraded && critical == 0 {
		slog.Error("tamper-check: coverage incomplete — reporting not-clean", "tenants_skipped", skipped, "tenants_total", len(tenantIDs))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"is_clean":           isClean,
		"issues":             issues,
		"issue_count":        len(issues),
		"critical_count":     critical,
		"events_verified":    totalVerified,
		"unhashed_events":    unhashed,
		"redacted_events":    redacted,
		"tenants_checked":    checked,
		"tenants_skipped":    skipped,
		"hash_chain_enabled": domain.IsHashChainEnabled(),
		"alert_triggered":    alertTriggered,
		"incident_recorded":  incidentRecorded,
		"checks_run":         []string{"hash_chain_verification", "chain_linkage", "gap_detection", "timestamp_anomaly"},
		"verified_at":        time.Now().UTC().Format(time.RFC3339),
		"recommendation": func() string {
			if critical > 0 {
				return "integrity issues detected — investigate immediately"
			}
			if degraded {
				return fmt.Sprintf("coverage incomplete — %d of %d tenant(s) could not be verified", skipped, len(tenantIDs))
			}
			return "audit log integrity verified — no tampering detected"
		}(),
	})
}

// loadChainEvents fetches the most recent events (up to limit) for one
// tenant and returns them in chain order (oldest first).
func (s *HTTPServer) loadChainEvents(r *http.Request, tenantID uuid.UUID, limit int) ([]*auditChainRow, error) {
	rows, err := s.pool.Query(r.Context(), `
		SELECT id, tenant_id, actor_type, NULLIF(actor_id, '00000000-0000-0000-0000-000000000000'),
		       COALESCE(actor_name,''), action,
		       COALESCE(resource_type, ''), NULLIF(resource_id, '00000000-0000-0000-0000-000000000000'),
		       COALESCE(resource_name,''), result,
		       COALESCE(host(ip_address), ''),
		       COALESCE(user_agent,''), COALESCE(request_id,''),
		       COALESCE(prev_hash, ''), COALESCE(hash, ''),
		       created_at, COALESCE(metadata, '{}')
		FROM audit_events
		WHERE tenant_id = $1
		ORDER BY created_at ASC, id ASC
		LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*auditChainRow
	for rows.Next() {
		e := domain.AuditEvent{}
		var metaBytes []byte
		if err := rows.Scan(
			&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.ActorName, &e.Action,
			&e.ResourceType, &e.ResourceID, &e.ResourceName, &e.Result,
			&e.IPAddress, &e.UserAgent, &e.RequestID,
			&e.PrevHash, &e.Hash, &e.CreatedAt, &metaBytes,
		); err != nil {
			return nil, err
		}
		row := &auditChainRow{event: e}
		if len(metaBytes) > 0 {
			var meta map[string]any
			if json.Unmarshal(metaBytes, &meta) == nil {
				e.Metadata = meta // populate for hash verification
				if v, ok := meta["pii_redacted"].(bool); ok && v {
					row.piiRedacted = true
				}
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func uuidToStr(u *uuid.UUID) string {
	if u == nil {
		return ""
	}
	return u.String()
}

// verifyEventChain runs all integrity checks over one tenant's chain.
// Returns (verified, unhashed, redacted, issues).
func verifyEventChain(rows []*auditChainRow) (int, int, int, []TamperIssue) {
	issues := []TamperIssue{}
	verified, unhashed, redacted := 0, 0, 0

	var prev *domain.AuditEvent
	for i, row := range rows {
		e := &row.event

		if e.Hash == "" {
			unhashed++
			prev = e
			continue
		}

		// Chain linkage: prev_hash must equal the previous hashed event's hash.
		if i > 0 && prev != nil && prev.Hash != "" && e.PrevHash != "" && e.PrevHash != prev.Hash {
			issues = append(issues, TamperIssue{
				Type:        "chain_link_break",
				Description: fmt.Sprintf("event %s prev_hash does not match previous event %s hash — possible deletion or reordering", e.ID, prev.ID),
				EventID:     e.ID.String(),
				Severity:    "critical",
			})
		}

		// Content integrity: recompute the HMAC hash from stored fields.
		if row.piiRedacted {
			// GDPR-erased event: content was intentionally anonymized, so the
			// stored hash no longer matches a recompute. Linkage is still
			// verified above; the redaction marker must be present (it is).
			redacted++
		} else if domain.IsHashChainEnabled() {
			if !e.VerifyHash(e.PrevHash) {
				// Debug: compute expected hash to identify field mismatch
				expected := e.ComputeHash(e.PrevHash)
				issues = append(issues, TamperIssue{
					Type:        "hash_chain_break",
					Description: fmt.Sprintf("event %s hash mismatch — stored=%s expected=%s action=%s ip=[%s] actorType=[%s] result=[%s] actorID=[%s] resType=[%s] resID=[%s] created=%d", e.ID, e.Hash[:12], expected[:12], e.Action, e.IPAddress, e.ActorType, e.Result, uuidToStr(e.ActorID), e.ResourceType, uuidToStr(e.ResourceID), e.CreatedAt.UnixNano()),
					EventID:     e.ID.String(),
					Severity:    "critical",
				})
			} else {
				verified++
			}
		}

		// Timestamp anomaly: out-of-order timestamps in chain order.
		if prev != nil && e.CreatedAt.Before(prev.CreatedAt) {
			issues = append(issues, TamperIssue{
				Type:        "timestamp_anomaly",
				Description: fmt.Sprintf("event %s created_at %s is before previous event %s", e.ID, e.CreatedAt.Format(time.RFC3339), prev.ID),
				EventID:     e.ID.String(),
				Severity:    "low",
			})
		}

		prev = e
	}
	return verified, unhashed, redacted, issues
}

// recordTamperIncident persists a tamper-detection incident to audit_incidents.
// Returns an error when the incident could NOT be persisted, so the caller can
// reflect that honestly in the tamper-check verdict.
func (s *HTTPServer) recordTamperIncident(r *http.Request, issues []TamperIssue, eventsVerified int) error {
	critical := []TamperIssue{}
	for _, i := range issues {
		if i.Severity == "critical" {
			critical = append(critical, i)
		}
	}
	if len(critical) > 20 {
		critical = critical[:20]
	}
	data := map[string]any{
		"id":              "tamper-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"type":            "tamper_detected",
		"title":           "Audit log integrity violation detected",
		"severity":        "critical",
		"status":          "open",
		"issues":          critical,
		"issue_count":     len(issues),
		"events_verified": eventsVerified,
		"detected_at":     time.Now().UTC().Format(time.RFC3339),
		"source":          "tamper-check",
	}
	dataJSON, err := json.Marshal(data)
	if err != nil {
		return err
	}
	id := data["id"].(string)
	if _, err := s.pool.Exec(r.Context(),
		`INSERT INTO audit_incidents (id, data) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET data = $2`,
		id, string(dataJSON)); err != nil {
		slog.Error("tamper incident insert failed", "error", err)
		return err
	}
	return nil
}

// handleRepairChain recomputes all hash chain hashes for a tenant.
// POST /api/v1/audit/repair-chain?tenant_id=<uuid>
// Recomputes prev_hash + hash for every event in chain order.
func (s *HTTPServer) handleRepairChain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if !domain.IsHashChainEnabled() {
		writeJSONError(w, http.StatusBadRequest, "hash chain not enabled")
		return
	}

	// (#84 follow-up R38) header-authoritative on a DESTRUCTIVE operation:
	// the old query-first order let a mismatched client query silently win
	// over the JWT-derived header and repair another tenant's chain.
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		writeJSONError(w, http.StatusBadRequest, "tenant_id is required")
		return
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid tenant_id")
		return
	}

	// (#10) SECURITY/perf: stream the chain in keyset batches instead of
	// loading the entire tenant history into memory (the unbounded slice
	// could OOM the audit service on tenants with long retention). Chain
	// order is preserved: batches follow (created_at, id) ascending and
	// prevHash carries across batches.
	// (#41 R18) The previous session-scoped `SET app.allow_audit_mutation`
	// ran on an arbitrary pooled connection: it (a) left the GUC poisoned
	// on whatever conn it landed on and (b) did NOT apply to the repair
	// UPDATEs below, which each acquired different conns and were rejected
	// by the WORM trigger - repairs silently never worked. Repairs now run
	// per read-batch inside a short transaction with SET LOCAL (same
	// pattern as cmd/repair-chain), which scopes the GUC to exactly the
	// UPDATEs that need it.

	const repairBatch = 1000
	prevHash := ""
	total, repaired := 0, 0
	lastCreatedAt := time.Time{}
	lastID := uuid.UUID{}

	for {
		rows, err := s.pool.Query(r.Context(), `
			SELECT id, tenant_id, actor_type, NULLIF(actor_id, '00000000-0000-0000-0000-000000000000'),
			       COALESCE(actor_name,''), action,
			       COALESCE(resource_type, ''), NULLIF(resource_id, '00000000-0000-0000-0000-000000000000'),
			       COALESCE(resource_name,''), result,
			       COALESCE(host(ip_address), ''),
			       COALESCE(user_agent,''), COALESCE(request_id,''),
			       created_at
			FROM audit_events
			WHERE tenant_id = $1 AND (created_at, id) > ($2, $3)
			ORDER BY created_at ASC, id ASC
			LIMIT $4`, tenantID, lastCreatedAt, lastID, repairBatch)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}

		// Drain the read batch fully (bounded: repairBatch) before any
		// repair tx, so UPDATEs never share an open rows cursor.
		events := make([]domain.AuditEvent, 0, repairBatch)
		batch := 0
		for rows.Next() {
			var e domain.AuditEvent
			if err := rows.Scan(
				&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.ActorName, &e.Action,
				&e.ResourceType, &e.ResourceID, &e.ResourceName, &e.Result,
				&e.IPAddress, &e.UserAgent, &e.RequestID, &e.CreatedAt,
			); err != nil {
				rows.Close()
				writeJSONError(w, http.StatusInternalServerError, "internal server error")
				return
			}
			events = append(events, e)
			batch++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		rows.Close()

		// Repair pass for this batch: one short tx, GUC scoped via SET LOCAL.
		pending := events[:0]
		for i := range events {
			e := &events[i]
			e.PrevHash = prevHash
			newHash := e.ComputeHash(prevHash)
			if newHash != e.Hash || e.PrevHash != prevHash {
				e.Hash = newHash
				pending = append(pending, *e)
			}
			prevHash = newHash
			lastCreatedAt = e.CreatedAt
			lastID = e.ID
			total++
		}
		if len(pending) > 0 {
			batchRepaired := 0
			tx, err := s.pool.Begin(r.Context())
			if err == nil {
				_, err = tx.Exec(r.Context(), `SET LOCAL app.allow_audit_mutation = 'on'`)
			}
			for err == nil && len(pending) > 0 {
				e := pending[0]
				pending = pending[1:]
				if _, uerr := tx.Exec(r.Context(),
					`UPDATE audit_events SET prev_hash = $1, hash = $2 WHERE id = $3`,
					e.PrevHash, e.Hash, e.ID); uerr != nil {
					err = uerr
					slog.Error("repair-chain update failed", "id", e.ID, "error", err)
					break
				}
				batchRepaired++
			}
			if err != nil {
				// (#49 R21) pool.Begin returns a nil Tx on error; Rollback on
				// the nil interface panics (masked by main.go's recover as an
				// opaque 500 with the real cause never logged). Discriminate
				// the failure classes and log both.
				if tx == nil {
					slog.Error("repair-chain begin failed", "error", err)
				} else {
					slog.Error("repair-chain tx failed - rolled back", "error", err)
					_ = tx.Rollback(r.Context())
				}
				// (R65) The failed batch was rolled back. Two failure modes
				// must NOT be papered over with a 200:
				//  1. "repaired" would count rows that were never committed;
				//  2. prevHash has already advanced in memory as if this
				//     batch had landed, so continuing to later batches would
				//     re-hash them against a prev_hash that does not exist in
				//     the DB - the repair itself would forge a new broken
				//     link. Abort the whole repair instead (earlier committed
				//     batches stay repaired; rerunning repairs idempotently
				//     from the head fixes the rest).
				writeJSONError(w, http.StatusInternalServerError,
					"repair-chain aborted: batch transaction failed; earlier committed batches remain repaired")
				return
			}
			if cerr := tx.Commit(r.Context()); cerr != nil {
				slog.Error("repair-chain commit failed", "error", cerr)
				// Same as above: this batch never landed; do not let later
				// batches re-hash against a phantom prevHash and do not
				// report a padded "repaired" count.
				writeJSONError(w, http.StatusInternalServerError,
					"repair-chain aborted: batch commit failed; earlier committed batches remain repaired")
				return
			}
			repaired += batchRepaired
		}
		if batch < repairBatch {
			break // last batch reached - chain fully processed
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"tenant_id":    tenantIDStr,
		"total_events": total,
		"repaired":     repaired,
		"repaired_at":  time.Now().UTC().Format(time.RFC3339),
	})
}
