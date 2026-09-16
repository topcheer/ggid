package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/ggid/ggid/pkg/delegation"
	"github.com/google/uuid"
)

type Delegation struct {
	ID          string    `json:"id"`
	DelegatedTo string    `json:"delegated_to"`
	Scope       []string  `json:"scope"`
	StartDate   time.Time `json:"start_date"`
	EndDate     time.Time `json:"end_date"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

func (h *HTTPHandler) handleDelegations(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	uid := userID.String()
	switch r.Method {
	case http.MethodPost:
		// SECURITY (R10): tenant context mandatory — empty-tenant rows were
		// previously created and then visible to every tenant in GET.
		if r.Header.Get("X-Tenant-ID") == "" {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		// (#262 R106) admin gate: this route sits outside the gateway admin
		// prefixes - previously any authenticated user could forge
		// delegation rows for arbitrary user UUIDs (same class as #259).
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var req struct {
			DelegatedTo string   `json:"delegated_to"`
			Scope       []string `json:"scope"`
			StartDate   string   `json:"start_date"`
			EndDate     string   `json:"end_date"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		// (#262 R106) target must be a real user reference, not free text.
		if _, err := uuid.Parse(req.DelegatedTo); err != nil {
			writeJSONError(w, http.StatusBadRequest, "delegated_to must be a valid user UUID")
			return
		}
		// (#262 R106) scope whitelist (#87 R39 pattern): free-text scopes let
		// callers invent whatever a lenient downstream check might match.
		validDelegationScopes := map[string]bool{"support": true, "audit": true, "full": true}
		if len(req.Scope) == 0 {
			writeJSONError(w, http.StatusBadRequest, "scope required (support|audit|full)")
			return
		}
		for _, sc := range req.Scope {
			if !validDelegationScopes[sc] {
				writeJSONError(w, http.StatusBadRequest, "invalid scope: "+sc+" (allowed: support, audit, full)")
				return
			}
		}
		// (#262 R106) dates: parse errors were silently discarded (a malformed
		// end_date silently became +7d while the caller believed their value
		// applied); past end dates were persisted as status:active forever;
		// 9999 end dates made delegations permanent (the exact hole #87 R39
		// fixed for impersonation consent). EndDate is now REQUIRED, must be
		// in the future, bounded by maxDelegationLifetime, and after start.
		// (#533 A2 R31) hoisted to pkg/delegation: this local copy had drifted
		// to 30d while auth's (#177 R70) picked 7d for the same hole - the
		// shared truth is the stricter 7d, which only tightens.
		const maxDelegationLifetime = delegation.MaxLifetime
		now := time.Now().UTC()
		if req.EndDate == "" {
			writeJSONError(w, http.StatusBadRequest, "end_date required (RFC3339)")
			return
		}
		end, err := time.Parse(time.RFC3339, req.EndDate)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "end_date must be RFC3339")
			return
		}
		if !end.After(now) {
			writeJSONError(w, http.StatusBadRequest, "end_date must be in the future")
			return
		}
		if end.After(now.Add(maxDelegationLifetime)) {
			writeJSONError(w, http.StatusBadRequest, "end_date exceeds the maximum delegation lifetime (7 days)")
			return
		}
		start := now
		if req.StartDate != "" {
			start, err = time.Parse(time.RFC3339, req.StartDate)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "start_date must be RFC3339")
				return
			}
		}
		if !end.After(start) {
			writeJSONError(w, http.StatusBadRequest, "end_date must be after start_date")
			return
		}
		d := &Delegation{ID: "dlg-" + uuid.New().String()[:8], DelegatedTo: req.DelegatedTo, Scope: req.Scope, StartDate: start, EndDate: end, Status: "active", CreatedAt: now}
		if h.identityPolicyMap != nil {
			if serr := h.identityPolicyMap.Store(r.Context(), "identity_delegations", d.ID, map[string]any{
				"user_id": uid, "tenant_id": r.Header.Get("X-Tenant-ID"), "delegated_to": d.DelegatedTo, "scope": d.Scope,
				"start_date": d.StartDate, "end_date": d.EndDate, "status": d.Status,
			}); serr != nil {
				// (#465 R259) adjacent write-path sibling: 201 with the
				// delegation un-persisted fabricated a grant.
				writeJSONError(w, http.StatusInternalServerError, "failed to persist delegation")
				return
			}
		}
		writeJSON(w, http.StatusCreated, d)
	case http.MethodGet:
		// Tenant context mandatory — rows are filtered by it (R158: the
		// list previously matched user_id only across ALL tenants).
		callerTenant := r.Header.Get("X-Tenant-ID")
		if callerTenant == "" {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		var result []map[string]any
		now := time.Now().UTC()
		if h.identityPolicyMap != nil {
			rows, lerr := h.identityPolicyMap.List(r.Context(), "identity_delegations")
			if lerr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to list delegations")
				return
			}
			for _, row := range rows {
				if getString(row, "user_id") != uid {
					continue
				}
				if tid := getString(row, "tenant_id"); tid != "" && tid != callerTenant {
					continue
				}
				// (#262 R106) expired delegations previously stayed "active"
				// forever - report the derived status instead of the stale one.
				if endStr := getString(row, "end_date"); endStr != "" {
					if end, err := time.Parse(time.RFC3339, endStr); err == nil && !end.After(now) {
						row["status"] = "expired"
					}
				}
				result = append(result, row)
			}
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"delegations": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
