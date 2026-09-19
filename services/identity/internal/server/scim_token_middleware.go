package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

// scimTokenAuth is middleware that authenticates /scim/v2/ requests using
// SCIM bearer tokens (ggid_scim_*). The token's tenant_id overrides any
// X-Tenant-ID header (prevents cross-tenant access).
func (h *HTTPHandler) scimTokenAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only apply SCIM token auth to /scim/v2/ paths.
		// Exception: /scim/v2/Me uses JWT auth (via gateway X-User-ID), not SCIM tokens.
		// Cover both the canonical /scim/v2/ routes and the /api/v1/scim/
		// aliases — the aliases previously bypassed SCIM token auth and
		// trusted only the X-Tenant-ID header (R10 P1).
		isAlias := strings.HasPrefix(r.URL.Path, "/api/v1/scim/")
		isSCIM := strings.HasPrefix(r.URL.Path, "/scim/v2/") || isAlias
		if !isSCIM || r.URL.Path == "/scim/v2/Me" {
			next.ServeHTTP(w, r)
			return
		}

		authHeader := r.Header.Get("Authorization")
		if !strings.HasPrefix(authHeader, "Bearer "+scimTokenPrefix) {
			// On the /api/v1/scim/ aliases, a gateway-verified JWT admin
			// context (X-Scopes + X-Tenant-ID are stripped and re-derived
			// by the gateway) is an accepted alternative credential —
			// console/SDK use JWTs, external IdPs use SCIM tokens.
			if isAlias && r.Header.Get("X-Tenant-ID") != "" {
				// (#898 R33) SECURITY: the gateway attestation is the relay
				// HMAC this request already passed (RelayAuthPathOnly: every
				// non-whitelisted path requires a valid, method+path-bound
				// signature; whitelisted unsigned paths get their identity
				// headers stripped, so a forged X-Scopes never survives). The
				// gateway strip-then-rederives X-Scopes/X-Tenant-ID from the
				// verified JWT — a non-empty tenant + admin scope here proves
				// transit through the gateway. The previous X-Internal-Secret
				// equality check had NO injector anywhere in the fleet (the
				// gateway signs X-Internal-Signature, never this header), so
				// the documented console/SDK JWT route could never satisfy
				// it — a dead credential path that 401'd 100% of the time.
				// (#463 R260) delegate to the sb* canonical family.
				if sbHasAdminScope(r.Header.Get("X-Scopes")) {
					next.ServeHTTP(w, r)
					return
				}
			}
			// SECURITY: SCIM endpoints require a valid SCIM bearer token.
			// No token = no access (prevent unauthenticated user management).
			w.Header().Set("Content-Type", "application/scim+json")
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"detail":"SCIM bearer token required","status":"401"}`))
			return
		}

		token := strings.TrimPrefix(authHeader, "Bearer ")
		if h.scimRepo == nil {
			// (#505 R292) RFC 7644 envelope - was ad-hoc {"error":...},
			// a second schema on the same auth surface.
			w.Header().Set("Content-Type", "application/scim+json")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"detail":"SCIM not configured","status":"503"}`))
			return
		}

		tokenHash := hashSCIMToken(token)
		scimToken, err := h.scimRepo.FindByHash(r.Context(), tokenHash)
		if err != nil || scimToken == nil {
			slog.Warn("SCIM auth: invalid or revoked token", "remote_addr", r.RemoteAddr)
			// (#505 R292) RFC 7644 envelope - was ad-hoc {"error":...}.
			w.Header().Set("Content-Type", "application/scim+json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"detail":"invalid SCIM token","status":"401"}`))
			return
		}

		// Check expiry.
		if scimToken.ExpiresAt != nil && scimToken.ExpiresAt.Before(time.Now()) {
			// (#505 R292) RFC 7644 envelope - was ad-hoc {"error":...}.
			w.Header().Set("Content-Type", "application/scim+json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"detail":"SCIM token expired","status":"401"}`))
			return
		}

		// Inject tenant context from the token (overrides any header).
		ctx := r.Context()
		tc := &ggidtenant.Context{
			TenantID:       scimToken.TenantID,
			IsolationLevel: ggidtenant.IsolationShared,
		}
		ctx = ggidtenant.WithContext(ctx, tc)

		// Update last_used_at (async, best-effort).
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("scim UpdateLastUsed panic", "error", r)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			h.scimRepo.UpdateLastUsed(ctx, scimToken.ID)
		}()

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// hashSCIMToken hashes a SCIM token using HMAC-SHA256 with a server-side secret key.
// This is deterministic (O(1) DB lookup) but safe against DB-only leaks —
// an attacker who steals the DB cannot reverse the hashes without the HMAC key.
// The key is loaded from GGID_INTERNAL_SECRET (same env var used for internal auth).
func hashSCIMToken(plaintext string) string {
	secret := os.Getenv("GGID_INTERNAL_SECRET")
	if secret == "" {
		slog.Error("GGID_INTERNAL_SECRET not set — SCIM token hashing refuses to operate with insecure default")
		return "" // empty hash → lookup will never match → fail-closed
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(plaintext))
	return hex.EncodeToString(mac.Sum(nil))
}
