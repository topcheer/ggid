package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/google/uuid"
)

// authMethodPolicyRequest is the DTO for create/update operations.
type authMethodPolicyRequest struct {
	GroupID          string   `json:"group_id"`
	RequiredMethods  []string `json:"required_methods"`
	ForbiddenMethods []string `json:"forbidden_methods"`
	Priority         int      `json:"priority"`
}

// SetAuthMethodPolicyRepo injects the DB-backed repository.
func (h *Handler) SetAuthMethodPolicyRepo(repo *repository.AuthMethodPolicyRepository) {
	h.authMethodPolicyRepo = repo
}

// handleAuthMethodPolicies handles CRUD for /api/v1/auth/method-policies.
func (h *Handler) handleAuthMethodPolicies(w http.ResponseWriter, r *http.Request) {
	// Extract tenant context.
	tc, err := tenant.FromContext(r.Context())
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "tenant context required")
		return
	}
	// (#943 R53) SECURITY: mutation gate per the family canon
	// (conditional_access_handler.go:42 / admin_config.go:23 / cae_handler.go:47)
	// - the only gate used to be tenant context, so ANY tenant member could
	// POST/PUT/DELETE tenant-wide auth-hardening policy (e.g. forbid
	// webauthn/totp for an arbitrary group_id, degrading the auth surface).
	// GET stays tenant-scoped read.
	if r.Method != http.MethodGet && !hasAdminScope(r) {
		errors.WriteSimpleAPIError(w, http.StatusForbidden, "FORBIDDEN", "admin scope required")
		return
	}

	// Route by method + path suffix.
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/method-policies")

	switch {
	case r.Method == http.MethodGet && path == "" || path == "/":
		h.listAuthMethodPolicies(w, r, tc.TenantID)
	case r.Method == http.MethodPost && path == "" || path == "/":
		h.createAuthMethodPolicy(w, r, tc.TenantID)
	case r.Method == http.MethodPut && strings.HasPrefix(path, "/"):
		h.updateAuthMethodPolicy(w, r, tc.TenantID, strings.TrimPrefix(path, "/"))
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/"):
		h.deleteAuthMethodPolicy(w, r, tc.TenantID, strings.TrimPrefix(path, "/"))
	default:
		errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

func (h *Handler) listAuthMethodPolicies(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID) {
	if h.authMethodPolicyRepo == nil {
		writeJSON(w, http.StatusOK, []interface{}{})
		return
	}
	policies, err := h.authMethodPolicyRepo.ListByTenant(r.Context(), tenantID)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to list policies")
		return
	}
	writeJSON(w, http.StatusOK, policies)
}

func (h *Handler) createAuthMethodPolicy(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID) {
	var req authMethodPolicyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}
	if req.GroupID == "" {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "group_id is required")
		return
	}

	// (#483(F) R274) RequiredMethods/ForbiddenMethods were persisted
	// verbatim: one typo'd entry ('webauthnn') can never match a real
	// method downstream - a required list that matches nothing locks the
	// whole group out of authentication until the row is fixed. Validate
	// against the documented factor universe (union of mfa_config
	// AllowedFactors and available_methods surfaces + backup_code).
	if msg := validateMethodLists(req.RequiredMethods, req.ForbiddenMethods); msg != "" {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_METHOD", msg)
		return
	}
	// (#483(D) R274) Priority persisted verbatim: negative or >1000
	// corrupts ORDER BY priority evaluation order (int32 overflow hits
	// an insert-time 500). Bound like geofencing_handler.
	if req.Priority < 0 || req.Priority > 1000 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_PRIORITY", "priority must be between 0 and 1000")
		return
	}

	policy := &repository.AuthMethodPolicy{
		ID:               uuid.New(),
		TenantID:         tenantID,
		GroupID:          req.GroupID,
		RequiredMethods:  req.RequiredMethods,
		ForbiddenMethods: req.ForbiddenMethods,
		Priority:         req.Priority,
	}

	if err := h.authMethodPolicyRepo.Create(r.Context(), policy); err != nil {
		// (#522 R303) typed classification: the repo translates PG 23505 to a
		// typed already_exists error - substring matching driver text breaks
		// silently on wording drift.
		if policyConflict(err) {
			errors.WriteSimpleAPIError(w, http.StatusConflict, "CONFLICT", "policy already exists for this group")
			return
		}
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to create policy")
		return
	}
	writeJSON(w, http.StatusCreated, policy)
}

// policyConflict reports whether err is the typed already-exists error
// (pkg/errors AsGGIDError unwraps chains via errors.As).
func policyConflict(err error) bool {
	ggErr, ok := errors.AsGGIDError(err)
	return ok && ggErr.Code == errors.ErrAlreadyExists
}

func (h *Handler) updateAuthMethodPolicy(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID, idStr string) {
	id, err := uuid.Parse(idStr)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_ID", "invalid policy ID")
		return
	}

	var req authMethodPolicyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}

	if msg := validateMethodLists(req.RequiredMethods, req.ForbiddenMethods); msg != "" {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_METHOD", msg)
		return
	}
	if req.Priority < 0 || req.Priority > 1000 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_PRIORITY", "priority must be between 0 and 1000")
		return
	}

	policy := &repository.AuthMethodPolicy{
		ID:               id,
		TenantID:         tenantID,
		GroupID:          req.GroupID,
		RequiredMethods:  req.RequiredMethods,
		ForbiddenMethods: req.ForbiddenMethods,
		Priority:         req.Priority,
	}

	if err := h.authMethodPolicyRepo.Update(r.Context(), policy); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to update policy")
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

func (h *Handler) deleteAuthMethodPolicy(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID, idStr string) {
	id, err := uuid.Parse(idStr)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_ID", "invalid policy ID")
		return
	}

	if err := h.authMethodPolicyRepo.Delete(r.Context(), id, tenantID); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusInternalServerError, "INTERNAL", "failed to delete policy")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validateMethodLists (#483(F) R274): closed enum check for
// required/forbidden method names. Empty lists are valid (no constraint).
var knownAuthMethods = map[string]bool{
	"password": true, "totp": true, "webauthn": true, "push": true,
	"sms": true, "email": true, "backup_code": true,
}

func validateMethodLists(required, forbidden []string) string {
	for _, m := range required {
		if !knownAuthMethods[m] {
			return "unknown required method: " + m
		}
	}
	for _, m := range forbidden {
		if !knownAuthMethods[m] {
			return "unknown forbidden method: " + m
		}
	}
	return ""
}
