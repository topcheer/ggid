package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// APIKey represents an API key for programmatic access (API response DTO).
type APIKey struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
	Status    string     `json:"status"`
	// Key is the plaintext secret, returned ONLY in the creation response.
	Key string `json:"key,omitempty"`
}

// toAPIKey converts a DB record to the API response DTO (without key_hash).
func (r *APIKeyRecord) toAPIKey() APIKey {
	return APIKey{
		ID:        r.ID.String(),
		Name:      r.Name,
		Scopes:    r.Scopes,
		CreatedAt: r.CreatedAt,
		ExpiresAt: r.ExpiresAt,
		LastUsed:  r.LastUsedAt,
		Status:    r.Status,
	}
}

// (#1006 R80) store seam for handleAPIKeys: the pool-backed *apiKeyRepo
// satisfies it; tests inject fakes to drive the rotate error taxonomy
// (not-found vs infra vs committed-but-undeliverable) without a live pool.
type apiKeysStore interface {
	CreateWithID(ctx context.Context, tenantID, keyID uuid.UUID, name, plaintextSecret string, scopes []string, expiresAt *time.Time) (*APIKeyRecord, error)
	ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]APIKeyRecord, error)
	GetByID(ctx context.Context, tenantID, id uuid.UUID) (*APIKeyRecord, error)
	UpdateStatus(ctx context.Context, tenantID, id uuid.UUID, status string) error
	Rotate(ctx context.Context, tenantID, id uuid.UUID, plaintextSecret string) (bool, error)
}

// handleAPIKeys handles GET/POST /api/v1/auth/api-keys and sub-paths.
func (h *Handler) handleAPIKeys(w http.ResponseWriter, r *http.Request) {
	var repo apiKeysStore
	if h.apiKeysStore != nil {
		repo = h.apiKeysStore
	} else {
		// All API key operations require a DB pool.
		if h.pool == nil {
			writeError(w, http.StatusServiceUnavailable, "database not available")
			return
		}
		repo = newAPIKeyRepo(h.pool)
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	// (#60 R30) Caller entitlements from the gateway-injected X-Scopes
	// header (client-supplied copies are stripped by the gateway and
	// re-derived from the JWT). Previously any tenant user could mint a
	// key with scopes their own roles never had - and API-key requests
	// bypass dynamic RBAC at the gateway, so the minted scope list WAS
	// the authorization.
	callerScopes := parseCallerScopes(r)
	isAdmin := false
	hasAPIKeyScope := false
	for _, sc := range callerScopes {
		if sc == "platform:admin" || sc == "tenant:admin" {
			isAdmin = true
		}
		if strings.HasPrefix(sc, "api-keys:") {
			hasAPIKeyScope = true
		}
	}
	// Management gate for tenant-wide operations (list/rotate/revoke):
	// admin or explicit api-keys management scope required.
	canManage := isAdmin || hasAPIKeyScope
	// (#398 R205) action-sensitive variant: HasPrefix(sc, "api-keys:")
	// alone used to satisfy the DESTRUCTIVE arms too, so a read-only
	// inventory key (api-keys:read, mintable via the create-arm
	// whitelist) could rotate/revoke every key in the tenant. Narrow
	// read scopes keep the List arm (inventory audit is legitimate);
	// rotate/revoke require a management-grade scope or admin.
	canRotateRevoke := isAdmin
	for _, sc := range callerScopes {
		switch sc {
		case "api-keys:manage", "api-keys:write", "api-keys:rotate":
			canRotateRevoke = true
		}
	}

	switch {
	// --- List ---
	case r.URL.Path == "/api/v1/auth/api-keys" && r.Method == http.MethodGet:
		// (#60 R30) Full-tenant key inventory (names + scopes) is admin /
		// api-keys-manager territory; previously any tenant user could
		// enumerate every key in the tenant.
		if !canManage {
			writeError(w, http.StatusForbidden, "api-keys management scope required to list tenant keys")
			return
		}
		records, err := repo.ListByTenant(r.Context(), tc.TenantID)
		if err != nil {
			slog.Error("api_keys: list failed", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to list api keys")
			return
		}
		keys := make([]APIKey, 0, len(records))
		for i := range records {
			keys = append(keys, records[i].toAPIKey())
		}
		writeJSON(w, http.StatusOK, keys)

	// --- Create ---
	case r.URL.Path == "/api/v1/auth/api-keys" && r.Method == http.MethodPost:
		var req struct {
			Name      string   `json:"name"`
			Scopes    []string `json:"scopes"`
			ExpiresAt string   `json:"expires_at"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.Name == "" {
			writeError(w, http.StatusBadRequest, "name is required")
			return
		}
		// SECURITY: Validate scopes against a whitelist. Prevent creating API keys
		// with wildcard (*) or admin scopes that bypass all permission checks.
		allowedScopePrefix := map[string]bool{
			"users:": true, "roles:": true, "audit:": true, "policies:": true,
			"oauth:": true, "org:": true, "identity:": true, "scim:": true,
			"webhooks:": true, "api-keys:": true, "settings:": true,
			"mfa:": true, "sessions:": true,
		}
		for _, sc := range req.Scopes {
			// Reject wildcards and admin scopes
			if sc == "*" || sc == "platform:admin" || sc == "tenant:admin" {
				writeError(w, http.StatusBadRequest, "cannot create API key with wildcard or admin scope")
				return
			}
			// Check scope has valid format (namespace:action)
			parts := strings.SplitN(sc, ":", 2)
			if len(parts) != 2 || !allowedScopePrefix[parts[0]+":"] {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid scope: %s", sc))
				return
			}
			// (#60 R30) Non-admin callers may only mint scopes they already
			// hold (fail-closed when no scope context is present).
			if !isAdmin && !callerHasScope(callerScopes, sc) {
				writeError(w, http.StatusForbidden, fmt.Sprintf("caller is not entitled to scope: %s", sc))
				return
			}
		}

		// Generate the key ID first so we can embed it in the secret.
		keyID := uuid.New()
		plain, err := ggidcrypto.GenerateRandomToken(24)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to generate api key")
			return
		}
		// Format: ggid_sk_<keyID_hex>_<random_secret>
		// The keyID enables O(1) DB lookup; the random part is verified via Argon2id.
		secret := "ggid_sk_" + keyID.String() + "_" + plain

		var expiresAt *time.Time
		if req.ExpiresAt != "" {
			// (#544 V4 R313) expired or zero timestamps used to be minted and
			// persisted as born-dead keys; the #528 canon window caps at 3650
			// days (cleanup_inactive/attestation/retention handlers).
			t, msg := validateAPIKeyExpiry(req.ExpiresAt, time.Now().UTC())
			if msg != "" {
				writeError(w, http.StatusBadRequest, msg)
				return
			}
			expiresAt = &t
		}

		// (#263 R107) quota claim BEFORE the insert: api_key_count was
		// advertised (MaxAPIKeys, default 5) but enforced nowhere - a tenant
		// could mint unlimited keys regardless of plan. Atomic conditional
		// UPSERT (same pattern as #261's user_count claim); insert failure
		// releases the reserved unit.
		limit, qerr := h.quotaAPIKeyLimit(r.Context(), tc.TenantID.String())
		if qerr != nil {
			writeError(w, http.StatusServiceUnavailable, "quota service unavailable")
			return
		}
		ok, qerr := h.quotaClaimAPIKey(r.Context(), tc.TenantID.String(), limit)
		if qerr != nil {
			writeError(w, http.StatusServiceUnavailable, "quota service unavailable")
			return
		}
		if !ok {
			writeError(w, http.StatusTooManyRequests, "API key quota exceeded for this tenant")
			return
		}

		rec, err := repo.CreateWithID(r.Context(), tc.TenantID, keyID, req.Name, secret, req.Scopes, expiresAt)
		if err != nil {
			h.quotaReleaseAPIKey(r.Context(), tc.TenantID.String())
			slog.Error("api_keys: create failed", "error", err)
			writeError(w, http.StatusInternalServerError, "failed to create api key")
			return
		}

		// Audit: API key created
		h.publishAuditEvent("api_key.create", "success", tc.TenantID, uuid.Nil)

		// Return the plaintext secret exactly once — it cannot be retrieved later.
		resp := rec.toAPIKey()
		resp.Key = secret
		writeJSON(w, http.StatusCreated, resp)

	// --- Rotate: POST /api/v1/auth/api-keys/{id}/rotate ---
	case strings.HasPrefix(r.URL.Path, "/api/v1/auth/api-keys/") && r.Method == http.MethodPost:
		// (#60 R30) Same management gate: rotating another user's key
		// replaces the credential that caller was never entitled to.
		if !canRotateRevoke {
			writeError(w, http.StatusForbidden, "api-keys management scope required")
			return
		}
		parts := splitPath(r.URL.Path)
		if len(parts) >= 6 && parts[5] == "rotate" {
			keyID, perr := uuid.Parse(parts[4])
			if perr != nil {
				writeError(w, http.StatusBadRequest, "invalid api key id")
				return
			}

			plain, err := ggidcrypto.GenerateRandomToken(24)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to generate api key")
				return
			}
			secret := "ggid_sk_" + keyID.String() + "_" + plain

			rotated, err := repo.Rotate(r.Context(), tc.TenantID, keyID, secret)
			if err != nil {
				slog.Error("api_keys: rotate failed", "error", err)
				// (#1006 R80) infra failure is NOT "not found": a dead store
				// answering 404 told the client the key was gone while it was
				// still active.
				writeError(w, http.StatusInternalServerError, "failed to rotate api key")
				return
			}
			if !rotated {
				// (#68 R32) unknown/tenant-mismatch/revoked must read as 404,
				// and the secret was generated for nothing.
				writeError(w, http.StatusNotFound, "API key not found or not rotatable")
				return
			}

			// (#68 R32) Audit: rotation replaces the credential - without
			// this event a rotate was invisible to the audit trail.
			h.publishAuditEvent("api_key.rotate", "success", tc.TenantID, uuid.Nil)

			// Fetch the updated record for the response.
			rec, err := repo.GetByID(r.Context(), tc.TenantID, keyID)
			if err != nil || rec == nil {
				// (#1006 R80) the rotation is COMMITTED and audited; the old
				// secret is already dead and the new plaintext secret is
				// delivered ONLY through this response. Answering 404 here
				// permanently lost the secret (key fully locked out) while
				// contradicting the success audit. Answer 500 with an explicit
				// recovery path instead - the key stays active, so an immediate
				// re-rotate re-issues a fresh deliverable secret.
				slog.Error("api_keys: rotate committed but post-rotate read-back failed", "key_id", keyID, "error", err)
				writeError(w, http.StatusInternalServerError, "rotation committed but secret delivery failed - rotate again to obtain a new secret")
				return
			}
			resp := rec.toAPIKey()
			resp.Key = secret
			writeJSON(w, http.StatusOK, resp)
			return
		}
		writeError(w, http.StatusNotFound, "unknown path")

	// --- Delete (revoke): DELETE /api/v1/auth/api-keys/{id} ---
	case strings.HasPrefix(r.URL.Path, "/api/v1/auth/api-keys/") && r.Method == http.MethodDelete:
		// (#60 R30) Same management gate: revoking another user's key is
		// a tenant-wide denial-of-service in the wrong hands.
		if !canRotateRevoke {
			writeError(w, http.StatusForbidden, "api-keys management scope required")
			return
		}
		parts := splitPath(r.URL.Path)
		if len(parts) < 5 {
			writeError(w, http.StatusBadRequest, "api key id is required")
			return
		}
		keyID, perr := uuid.Parse(parts[4])
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid api key id")
			return
		}

		if err := repo.UpdateStatus(r.Context(), tc.TenantID, keyID, "revoked"); err != nil {
			// (sa-151) 0 rows = unknown/tenant-mismatch/already-revoked:
			// 404 without decrementing the quota counter.
			writeError(w, http.StatusNotFound, "api key not found or already revoked")
			return
		}
		// (#263 R107) a revoked key no longer counts against the quota -
		// decrement so the slot is honestly reusable (was one of the
		// never-decremented residuals of the check-then-act era).
		h.quotaReleaseAPIKey(r.Context(), tc.TenantID.String())

		// Audit: API key revoked
		h.publishAuditEvent("api_key.delete", "success", tc.TenantID, uuid.Nil)

		writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// splitPath splits a URL path into segments.
func splitPath(path string) []string {
	var parts []string
	for _, p := range strings.Split(path, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// parseCallerScopes reads the gateway-injected X-Scopes header.
func parseCallerScopes(r *http.Request) []string {
	raw := r.Header.Get("X-Scopes")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	scopes := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			scopes = append(scopes, p)
		}
	}
	return scopes
}

// callerHasScope reports whether the caller's own scopes cover the
// requested scope (exact match, namespace wildcard, or global wildcard).
// (#749 R492) Case-insensitive like the canonical hasAuthScope
// (break_glass_handler.go, EqualFold) and the gateway ToLower family
// (#463/#743): mixed-case scopes previously rendered opposite verdicts
// between the auth gate and this entitlement check (fail-closed direction).
func callerHasScope(callerScopes []string, want string) bool {
	for _, sc := range callerScopes {
		if strings.EqualFold(sc, want) || sc == "*" {
			return true
		}
		if strings.HasSuffix(sc, ":*") && strings.HasPrefix(strings.ToLower(want), strings.ToLower(strings.TrimSuffix(sc, "*"))) {
			return true
		}
	}
	return false
}

// validateAPIKeyExpiry parses and validates an API-key expires_at against
// the #528 canon window (#544 V4 R313): must be RFC3339, in the future, and
// at most 3650 days out. Returns the parsed time, or a rejection message.
func validateAPIKeyExpiry(s string, now time.Time) (time.Time, string) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, "invalid expires_at format, expected RFC3339"
	}
	if !t.After(now) {
		return time.Time{}, "expires_at must be in the future"
	}
	if t.After(now.Add(3650 * 24 * time.Hour)) {
		return time.Time{}, "expires_at exceeds the 3650-day maximum"
	}
	return t, ""
}
