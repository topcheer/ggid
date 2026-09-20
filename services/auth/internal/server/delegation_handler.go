package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	stderrors "errors"

	"github.com/ggid/ggid/pkg/delegation"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// handleDelegations is the full CRUD handler for delegations.
// GET    /api/v1/auth/delegations       — list current user's delegations
// POST   /api/v1/auth/delegations       — create delegation
// DELETE /api/v1/auth/delegations/:id   — revoke delegation
// GET    /api/v1/auth/delegations/check — check if delegation is valid
func (h *Handler) handleDelegations(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/delegations")
	path = strings.TrimPrefix(path, "/")

	if path == "" || path == "/" {
		switch r.Method {
		case http.MethodGet:
			h.delegationList(w, r)
		case http.MethodPost:
			h.delegationCreate(w, r)
		default:
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	if path == "check" {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.delegationCheck(w, r)
		return
	}

	// It's a :id path.
	if r.Method == http.MethodDelete {
		h.delegationRevoke(w, r, path)
		return
	}
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (h *Handler) delegationList(w http.ResponseWriter, r *http.Request) {
	if h.delRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}
	userIDStr := r.Header.Get("X-User-ID")
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid X-User-ID header required")
		return
	}
	delegations, err := h.delRepo.ListByUser(r.Context(), tc.TenantID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list delegations")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"delegations": delegations,
		"count":       len(delegations),
	})
}

func (h *Handler) delegationCreate(w http.ResponseWriter, r *http.Request) {
	if h.delRepo == nil {
		// (#177 R70 rider) a POST returning an empty-200 masqueraded
		// "not configured" as success; 503 is the honest failure (List's
		// empty-array 200 is defensible for reads, this was not).
		writeError(w, http.StatusServiceUnavailable, "delegations not configured")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	var req struct {
		DelegateeID string   `json:"delegatee_id"`
		Scopes      []string `json:"scopes"`
		ResourceID  string   `json:"resource_id"`
		ExpiresIn   int      `json:"expires_in_hours"` // convenience: hours from now
		ExpiresAt   string   `json:"expires_at"`       // ISO 8601
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	delegatorID := r.Header.Get("X-User-ID")
	if delegatorID == "" {
		writeError(w, http.StatusBadRequest, "X-User-ID header required")
		return
	}
	// (#963 R60) both ID columns are UUID NOT NULL - a garbage string
	// used to pass ValidateDelegation (which never parsed UUIDs) and
	// surface as a 22P02 500 from the INSERT. Fail closed as 400.
	if _, err := uuid.Parse(delegatorID); err != nil {
		writeError(w, http.StatusBadRequest, "X-User-ID header must be a valid UUID")
		return
	}
	if _, err := uuid.Parse(req.DelegateeID); err != nil {
		writeError(w, http.StatusBadRequest, "delegatee_id must be a valid UUID")
		return
	}

	// Parse expiry.
	var expiresAt time.Time
	if req.ExpiresAt != "" {
		expiresAt, err = time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid expires_at (use RFC3339)")
			return
		}
	} else if req.ExpiresIn > 0 {
		expiresAt = time.Now().UTC().Add(time.Duration(req.ExpiresIn) * time.Hour)
	} else {
		writeError(w, http.StatusBadRequest, "expires_at or expires_in_hours required")
		return
	}
	// (#177 R70) cap the delegation lifetime: the only validation so far
	// rejected past dates, so expires_in_hours=876000 (100 years) or
	// expires_at=9999-12-31 yielded a de-facto permanent scoped delegation
	// that survives the grantor losing the scopes. Sibling impersonation
	// consent got a 24h cap in #87 R39 for exactly this class.
	// (#533 A2 R31) hoisted to pkg/delegation: identity had drifted its own
	// copy to 30d (#262 R106) while this one picked 7d (#177 R70).
	const maxDelegationLifetime = delegation.MaxLifetime
	if d := time.Until(expiresAt); d > maxDelegationLifetime {
		writeError(w, http.StatusBadRequest, "expires_at exceeds the maximum delegation lifetime (7 days)")
		return
	}

	d := &UserDelegation{
		TenantID:    tc.TenantID.String(),
		DelegatorID: delegatorID,
		DelegateeID: req.DelegateeID,
		Scopes:      req.Scopes,
		ResourceID:  req.ResourceID,
		ExpiresAt:   expiresAt,
	}
	if err := ValidateDelegation(d); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	// (#125 R52) SCOPE SUBSET: every requested scope must be held by the
	// delegator (gateway-injected X-Scopes). Previously ValidateDelegation
	// blacklisted only 4 literal words, so '*','tenant:admin','platform:*'
	// were mintable - and CheckDelegation honors '*' as a universal key.
	// Mirrors the api_keys_handler entitlements pattern (#60 R30).
	callerScopes := parseCallerScopes(r)
	// (#463 R260) admin flag via the canonical matcher (held map unchanged).
	held := make(map[string]bool, len(callerScopes))
	for _, sc := range callerScopes {
		held[sc] = true
	}
	// (#945 R54) the subset bypass is platform:admin ONLY. tenant:admin used
	// to bypass too - a tenant admin could mint delegations for scopes they
	// do NOT hold (including platform:admin itself), a cross-tier escalation
	// primitive that activates the moment delegation enforcement is wired
	// into the token/policy path (records persist in user_delegations).
	// Platform admins conceptually hold the platform scope universe; tenant
	// admins delegate what their role actually holds.
	isDelegAdmin := hasAuthScopeIn(callerScopes, "platform:admin")
	if len(callerScopes) == 0 && !isDelegAdmin {
		// fail-closed on absent entitlement evidence (same stance as #60)
		writeError(w, http.StatusForbidden, "no verifiable caller scopes")
		return
	}
	for _, want := range d.Scopes {
		if want == "*" {
			writeError(w, http.StatusBadRequest, "wildcard scope '*' cannot be delegated")
			return
		}
		if !isDelegAdmin && !held[want] {
			writeError(w, http.StatusForbidden, "scope not held by delegator: "+want)
			return
		}
	}

	if err := h.delRepo.Create(r.Context(), d); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create delegation")
		return
	}

	// Audit event.
	h.publishAuditEvent("delegation.create", "success", tc.TenantID, uuid.MustParse(delegatorID))

	writeJSON(w, http.StatusCreated, d)
}

func (h *Handler) delegationRevoke(w http.ResponseWriter, r *http.Request, id string) {
	if h.delRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}
	// (#125 R52) revocation is now tenant- and ownership-scoped (delegator
	// or delegatee, or admin) - it was reachable globally by id.
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}
	callerIDRaw := r.Header.Get("X-User-ID")
	callerID, err := uuid.Parse(callerIDRaw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "X-User-ID header required")
		return
	}
	// (#463 R260) canonical matcher.
	isAdmin := hasAuthScopeIn(parseCallerScopes(r), "platform:admin") || hasAuthScopeIn(parseCallerScopes(r), "tenant:admin")
	if err := h.delRepo.Revoke(r.Context(), tc.TenantID, callerID, id, isAdmin); err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "delegation not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to revoke delegation")
		return
	}

	// Audit event.
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
		userIDStr := r.Header.Get("X-User-ID")
		if uid, e := uuid.Parse(userIDStr); e == nil {
			h.publishAuditEvent("delegation.revoke", "success", tc.TenantID, uid)
		}
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked", "id": id})
}

func (h *Handler) delegationCheck(w http.ResponseWriter, r *http.Request) {
	if h.delRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	delegatorID := r.URL.Query().Get("delegator_id")
	delegateeID := r.URL.Query().Get("delegatee_id")
	scope := r.URL.Query().Get("scope")

	if delegatorID == "" || delegateeID == "" || scope == "" {
		writeError(w, http.StatusBadRequest, "delegator_id, delegatee_id, and scope query params required")
		return
	}

	degID, err := uuid.Parse(delegatorID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid delegator_id")
		return
	}
	deeID, err := uuid.Parse(delegateeID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid delegatee_id")
		return
	}

	// (#125 R52) ownership: only the delegator or the delegatee may query a
	// delegation pair; the response is {valid} only - the full object
	// (scopes/resource/expiry/id) was reconnaissance for revocation.
	callerIDRaw := r.Header.Get("X-User-ID")
	callerID, cErr := uuid.Parse(callerIDRaw)
	if cErr != nil || (callerID != degID && callerID != deeID) {
		writeError(w, http.StatusForbidden, "only the delegator or delegatee may check a delegation")
		return
	}
	valid, _ := h.delRepo.CheckDelegation(r.Context(), tc.TenantID, degID, deeID, scope)
	writeJSON(w, http.StatusOK, map[string]any{
		"valid": valid,
	})
}
