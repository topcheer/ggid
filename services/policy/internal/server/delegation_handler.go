package httpserver

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// POST /api/v1/policies/delegate — delegate permissions to another user
func (s *HTTPServer) handleDelegate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	// SECURITY: delegation requires admin scope (verifies delegator is authorized)
	scopes := r.Header.Get("X-Scopes")
	if !hasRole(scopes, "platform:admin") && !hasRole(scopes, "tenant:admin") {
		writeJSONError(w, http.StatusForbidden, "admin scope required for delegation")
		return
	}
	var req struct {
		DelegatorID  string   `json:"delegator_id"`
		DelegateeID  string   `json:"delegatee_id"`
		Permissions  []string `json:"permissions"`
		MaxDurationH int      `json:"max_duration_hours"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// (#494 R282) array cap: permissions had no size bound (sibling
	// MaxDurationH is capped at 720h); 1MB packs thousands of entries.
	if len(req.Permissions) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "permissions limited to 100 items"})
		return
	}
	hours := time.Duration(req.MaxDurationH) * time.Hour
	if hours <= 0 {
		hours = 24 * time.Hour // default 24h
	}
	// (#177 family, R184 sa-117 residual) mirror the delegated_admin 720h
	// cap: this sibling path accepted unbounded MaxDurationH while
	// delegated_admin_handler.go rejects >720h - same family, admin-only
	// and in-memory-store mitigated, but the asymmetry invited drift.
	if hours > 720*time.Hour {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "max_duration_hours exceeds the 720h maximum"})
		return
	}
	// SECURITY: Use caller's identity as delegator, not request body value.
	delegatorIDStr := r.Header.Get("X-User-ID")
	if delegatorIDStr == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	// (#569 D2 R324) strict parse: garbage -> 400, never a silent Nil flow.
	delegatorID, err := parseUUIDStrict(delegatorIDStr)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid user identity"})
		return
	}
	// SECURITY: extract tenant from header for isolation
	tenantID, err := parseUUIDStrict(r.Header.Get("X-Tenant-ID"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant header"})
		return
	}
	delegateeID, err := parseUUIDStrict(req.DelegateeID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid delegatee_id"})
		return
	}
	d, err := s.policySvc.DelegatePermissions(
		r.Context(),
		tenantID,
		delegatorID,
		delegateeID,
		req.Permissions, hours,
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// GET /api/v1/policies/delegations?user_id=X — list delegations for a user
func (s *HTTPServer) handleListDelegations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	// SECURITY: require tenant context
	tid, ok := requireTenantHeader(w, r)
	if !ok {
		return
	}
	// (#569 D2 R324) strict parse on the list path too.
	userID, err := parseUUIDStrict(r.URL.Query().Get("user_id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user_id"})
		return
	}
	tenantUUID, err := parseUUIDStrict(tid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant header"})
		return
	}
	delegations, err := s.policySvc.ListDelegations(context.Background(), tenantUUID, userID)
	if err != nil {
		log.Printf("delegation list error: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"delegations": delegations})
}

// parseUUIDStrict (#569 D2 R324) replaces the swallowed-error variant:
// malformed IDs returned 400 instead of silently flowing uuid.Nil into
// delegation writes (Nil-tenant rows invisible to every real-tenant query).
func parseUUIDStrict(s string) (uuid.UUID, error) {
	return uuid.Parse(strings.TrimSpace(s))
}
