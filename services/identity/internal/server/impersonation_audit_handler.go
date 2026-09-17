package server

import (
	ggidtenant "github.com/ggid/ggid/pkg/tenant"

	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// ImpersonationRecord tracks an impersonation session for audit purposes.
type ImpersonationRecord struct {
	ID           string     `json:"id"`
	Impersonator string     `json:"impersonator"`
	Target       string     `json:"target"`
	TenantID     string     `json:"tenant_id"`
	StartedAt    time.Time  `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	Duration     string     `json:"duration,omitempty"`
	ActionsTaken []string   `json:"actions_taken"`
	Reason       string     `json:"reason"`
	IPAddress    string     `json:"ip_address"`
	UserAgent    string     `json:"user_agent"`
}

// impersonationStore holds impersonation audit records.
type impersonationStore struct {
	mu      sync.RWMutex
	records []*ImpersonationRecord
}

var impersonationAudit = &impersonationStore{}

// RecordImpersonation adds a new impersonation audit entry.
func RecordImpersonation(impersonator, target, tenantID, reason, ip, ua string) *ImpersonationRecord {
	rec := &ImpersonationRecord{
		ID:           uuid.New().String(),
		Impersonator: impersonator,
		Target:       target,
		TenantID:     tenantID,
		StartedAt:    time.Now().UTC(),
		Reason:       reason,
		IPAddress:    ip,
		UserAgent:    ua,
		ActionsTaken: []string{},
	}
	impersonationAudit.mu.Lock()
	impersonationAudit.records = append(impersonationAudit.records, rec)
	impersonationAudit.mu.Unlock()
	return rec
}

// GET /api/v1/audit/impersonation?impersonator=X&target=Y&from=Y&to=Z
// Returns impersonation audit records with filtering.
func (h *HTTPHandler) handleImpersonationAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	impersonator := r.URL.Query().Get("impersonator")
	target := r.URL.Query().Get("target")
	// SECURITY (R10): caller tenant from context is mandatory and always
	// applied — the optional query param previously let a tenant admin
	// enumerate every tenant's impersonation records.
	// (#404 R208) the R10 comment claims context-mandatory tenant but the
	// code read the RAW header (spoofable) - honor the comment with
	// FromContext fail-closed, and add the admin gate both sibling ledger
	// readers already have (#275 R111 notification-log, #287 R117
	// privileged-ops).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tc, tcErr := ggidtenant.FromContext(r.Context())
	if tcErr != nil || tc == nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	tenantID := tc.TenantID.String()
	if tenantID == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	fromStr := r.URL.Query().Get("from")
	toStr := r.URL.Query().Get("to")

	var fromTime, toTime *time.Time
	// (#664 R56) honest 400 per the audit-service canon (evidence_package_
	// handler.go:121): a malformed window silently widened the query to
	// unbounded on a security-monitoring surface - an operator auditing
	// "impersonations since X" got the full history with HTTP 200.
	if fromStr != "" {
		t, err := time.Parse(time.RFC3339, fromStr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid 'from' timestamp (RFC3339 required)")
			return
		}
		fromTime = &t
	}
	if toStr != "" {
		t, err := time.Parse(time.RFC3339, toStr)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid 'to' timestamp (RFC3339 required)")
			return
		}
		toTime = &t
	}

	// (#841 R54) span discipline mirroring the audit service canon
	// (validateTimeSpan, #163 R66): reversed ranges 400, spans wider than
	// 366 days 400 - previously ?from=0001-01-01 accepted a 10000-year
	// window that O(n)-scanned and fully serialized the whole ledger.
	if fromTime != nil && toTime != nil {
		if !fromTime.Before(*toTime) {
			writeJSONError(w, http.StatusBadRequest, "'from' must be before 'to'")
			return
		}
		if toTime.Sub(*fromTime) > 366*24*time.Hour {
			writeJSONError(w, http.StatusBadRequest, "time range too wide (max 366 days)")
			return
		}
	}

	// (#693 R67) snapshot under RLock, serialize+write OUTSIDE the lock:
	// writeJSON marshals the whole (unbounded) ledger and writes to the
	// socket while start/stop writers block on Lock for that entire window
	// (lock-held IO, #683/#691 family). R10's copy discipline is preserved
	// by materializing the filtered slice under the lock.
	result := func() []*ImpersonationRecord {
		impersonationAudit.mu.RLock()
		defer impersonationAudit.mu.RUnlock()
		out := []*ImpersonationRecord{}
		for _, rec := range impersonationAudit.records {
			if impersonator != "" && rec.Impersonator != impersonator {
				continue
			}
			if target != "" && rec.Target != target {
				continue
			}
			if tenantID != rec.TenantID {
				continue
			}
			if fromTime != nil && rec.StartedAt.Before(*fromTime) {
				continue
			}
			if toTime != nil && rec.StartedAt.After(*toTime) {
				continue
			}

			// Compute duration if ended — on a local copy, never mutate the
			// shared record under RLock (data race, R10).
			if rec.EndedAt != nil {
				recCopy := *rec
				recCopy.Duration = recCopy.EndedAt.Sub(recCopy.StartedAt).String()
				rec = &recCopy
			}

			out = append(out, rec)
		}
		return out
	}()

	writeJSON(w, http.StatusOK, map[string]any{
		"records": result,
		"count":   len(result),
	})
}
