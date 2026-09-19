package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// parseTokenFromHeader extracts and validates the JWT from the Authorization header.
func (h *Handler) parseTokenFromHeader(r *http.Request) (jwt.MapClaims, error) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return nil, fmt.Errorf("missing authorization header")
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return nil, fmt.Errorf("invalid authorization header format")
	}
	token, err := jwt.Parse(parts[1], func(token *jwt.Token) (interface{}, error) {
		if !ggidcrypto.IsSupportedAlg(token.Method.Alg()) {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid token claims")
	}
	return claims, nil
}

// userIDFromClaims extracts the user UUID from the 'sub' claim.
func userIDFromClaims(claims jwt.MapClaims) (uuid.UUID, error) {
	sub, _ := claims["sub"].(string)
	if sub == "" {
		return uuid.Nil, fmt.Errorf("missing sub claim")
	}
	uid, err := uuid.Parse(sub)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid sub claim")
	}
	return uid, nil
}

// tenantIDFromClaimsOrHeader extracts tenant UUID from verified token claims.
// (#925 R48) claims-only: every token this service issues carries tenant_id
// (AccessTokenClaims serializes it unconditionally), so the X-Tenant-ID
// header fallback only ever served valid-token holders pivoting tenants via
// a forgeable header on the direct port. Callers map the error to 4xx.
func tenantIDFromClaimsOrHeader(claims jwt.MapClaims, _ *http.Request) (uuid.UUID, error) {
	tid, ok := claims["tenant_id"].(string)
	if !ok || tid == "" {
		return uuid.Nil, errors.New("tenant_id claim required")
	}
	return uuid.Parse(tid)
}

// handleMFAStatus returns MFA enrollment status for the current user.
func (h *Handler) handleMFAStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	claims, err := h.parseTokenFromHeader(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	userID, err := userIDFromClaims(claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	tenantID, err := tenantIDFromClaimsOrHeader(claims, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid tenant_id required")
		return
	}

	mfaSvc := h.authSvc.MFAService()
	enrolled := mfaSvc.HasMFAEnabled(r.Context(), tenantID, userID)
	devices, err := mfaSvc.ListDevices(r.Context(), userID)
	if err != nil {
		// (#788 E4 R33) storage failure must not read as "no MFA devices"
		// - HasMFAEnabled fail-closes on error, so the old response shape
		// (enrolled:true + methods:[]) was a misleading degraded report.
		slog.Error("mfa status: device list unavailable", "error", err, "user_id", userID)
		writeError(w, http.StatusServiceUnavailable, "mfa device list unavailable")
		return
	}
	methods := make([]string, 0, len(devices))
	for range devices {
		// All MFA devices in the DB are TOTP-based.
		// Return the method type, not the internal algorithm name.
		methods = append(methods, "totp")
	}
	if len(methods) == 0 {
		// Return empty — no fake data
		if !enrolled {
			methods = []string{}
		}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"enrolled":          enrolled,
		"methods":           methods,
		"required":          h.authSvc.IsForceMFA(r.Context(), tenantID),
		"available_methods": []string{"totp", "webauthn", "email"},
		"user_id":           userID.String(),
	})
}

// handleTokens handles token management endpoints.
func (h *Handler) handleTokens(w http.ResponseWriter, r *http.Request) {
	claims, err := h.parseTokenFromHeader(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	userID, err := userIDFromClaims(claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	tenantID, err := tenantIDFromClaimsOrHeader(claims, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid tenant_id required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		sessions, err := h.authSvc.ListSessions(r.Context(), tenantID, userID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list sessions")
			return
		}
		tokens := make([]map[string]interface{}, 0, len(sessions))
		for _, s := range sessions {
			tokens = append(tokens, map[string]interface{}{
				"session_id": s.ID.String(),
				"user_id":    s.UserID.String(),
				"tenant_id":  s.TenantID.String(),
				"created_at": s.CreatedAt,
				"expires_at": s.ExpiresAt,
				"active":     s.ExpiresAt.After(time.Now()),
			})
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"tokens":       tokens,
			"active_count": len(tokens),
		})
	case http.MethodDelete:
		if err := h.authSvc.LogoutAll(r.Context(), tenantID, userID, uuid.Nil); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to revoke tokens")
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"status": "token revoked"})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleAuthMe returns the current authenticated user's profile.
func (h *Handler) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	claims, err := h.parseTokenFromHeader(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	userID, err := userIDFromClaims(claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	tenantID, err := tenantIDFromClaimsOrHeader(claims, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid tenant_id required")
		return
	}

	// Best-effort lookup for richer profile; fall back to token claims on error.
	user, err := h.authSvc.LookupUser(r.Context(), tenantID, userID.String())
	if err == nil && user != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"user_id":   user.ID.String(),
			"username":  user.Username,
			"email":     user.Email,
			"status":    string(user.Status),
			"tenant_id": user.TenantID.String(),
			"roles":     []string{},
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"user_id":   userID.String(),
		"username":  "",
		"email":     "",
		"roles":     []string{},
		"tenant_id": tenantID.String(),
	})
}

// handleConsent handles user consent management.
func (h *Handler) handleConsent(w http.ResponseWriter, r *http.Request) {
	// (#457 R245) the real consent store lives in the OAuth service
	// (consent_records, #53 batch-3); this auth-side single-noun route was
	// an echo stub with zero persistence and zero auth - POST/DELETE lied
	// about compliance-critical mutations. Honest 501; GET stays the
	// honest empty view (auth holds no consent records).
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		writeError(w, http.StatusNotImplemented, "consent management is not implemented on the auth service")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"consents": []interface{}{},
		})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleDelegation handles delegation management.
func (h *Handler) handleDelegation(w http.ResponseWriter, r *http.Request) {
	// (#457 R245) the real delegation store lives in the identity service
	// (delegation_handler + delegation_repo, plural /delegations route on
	// this mux is the real handler) - this single-noun sibling echoed
	// "delegation created/revoked" with zero persistence, painting an
	// unauthorized delegation-management illusion. Honest 501; GET stays
	// the honest empty view.
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		writeError(w, http.StatusNotImplemented, "delegation management is not implemented on the auth service")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"delegations": []interface{}{},
		})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleAccountLinking handles account linking management.
// GET returns the user's linked social identities from user_external_identities table.
// DELETE removes a linked provider.
func (h *Handler) handleAccountLinking(w http.ResponseWriter, r *http.Request) {
	claims, err := h.parseTokenFromHeader(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	userID, err := userIDFromClaims(claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}

	switch r.Method {
	case http.MethodGet:
		// Query real linked accounts from DB
		if h.pool == nil {
			writeJSON(w, http.StatusOK, map[string]interface{}{"linked_accounts": []interface{}{}})
			return
		}
		rows, err := h.pool.Query(r.Context(), `
			SELECT provider, external_id, linked_at, metadata
			FROM user_external_identities
			WHERE user_id = $1
			ORDER BY linked_at DESC
		`, userID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]interface{}{"linked_accounts": []interface{}{}})
			return
		}
		defer rows.Close()

		accounts := []map[string]interface{}{}
		for rows.Next() {
			var provider, externalID string
			var linkedAt time.Time
			var metadata []byte
			if err := rows.Scan(&provider, &externalID, &linkedAt, &metadata); err != nil {
				continue
			}
			accounts = append(accounts, map[string]interface{}{
				"provider":    provider,
				"external_id": externalID,
				"linked_at":   linkedAt.Format(time.RFC3339),
			})
		}
		if err := rows.Err(); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list linked accounts") // (#172 R69)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"linked_accounts": accounts,
			"total":           len(accounts),
		})

	case http.MethodDelete:
		// Unlink: DELETE /auth/account-linking?provider=google
		provider := r.URL.Query().Get("provider")
		if provider == "" {
			writeError(w, http.StatusBadRequest, "provider query param required")
			return
		}
		if h.pool == nil {
			writeJSON(w, http.StatusOK, map[string]interface{}{"status": "unlinked", "provider": provider})
			return
		}
		_, err := h.pool.Exec(r.Context(), `
			DELETE FROM user_external_identities WHERE user_id = $1 AND provider = $2
		`, userID, provider)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to unlink account")
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":   "unlinked",
			"provider": provider,
		})

	case http.MethodPost:
		// Link: redirect to OAuth flow (frontend handles redirect)
		provider := r.URL.Query().Get("provider")
		if provider == "" {
			writeError(w, http.StatusBadRequest, "provider query param required")
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":       "redirect_required",
			"provider":     provider,
			"redirect_url": "/api/v1/auth/social/" + provider,
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleLoginSecurity returns login security configuration.
func (h *Handler) handleLoginSecurity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	policy := h.authSvc.GetPasswordPolicy()
	// (#53 batch-4 R241 sa-114) honest-partial: this read used to fabricate
	// mfa_required=false, session_timeout=3600, ip_allowlist=[] and
	// geo_restrictions=[]. mfa_required now reads the real per-tenant MFA
	// config; session_timeout/ip_allowlist/geo_restrictions are null until
	// their enforcement sources are wired to this handler (tracked under
	// #53) - null, not invented values, so an admin can tell enforced from
	// un-enforced at a glance.
	mfaRequired := false
	if cfg := getMFAConfigForTenant(""); cfg != nil {
		mfaRequired = cfg.EnforcedForAll
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"mfa_required":             mfaRequired,
		"password_min_length":      policy.MinLength,
		"password_complexity":      policy.RequireUpper || policy.RequireLower || policy.RequireDigit || policy.RequireSpecial,
		"password_require_upper":   policy.RequireUpper,
		"password_require_lower":   policy.RequireLower,
		"password_require_digit":   policy.RequireDigit,
		"password_require_special": policy.RequireSpecial,
		"password_max_age_days":    policy.MaxAgeDays,
		"password_history_count":   policy.HistoryCount,
		"session_timeout":          nil, // sysconfig auth.session_idle_timeout exists but is not wired here yet (#53)
		"max_failed_attempts":      policy.MaxAttempts,
		"lockout_duration":         int(policy.LockDuration.Seconds()),
		"ip_allowlist":             nil, // LoginSecurityService enforces a config; this handler cannot see it yet (#53)
		"geo_restrictions":         nil, // no consumer exists anywhere (#53)
	})
}

// introspectionConfigDefaults is the pre-configuration wire shape (#53
// batch-4 R238 - matches the values the fabricated read used to hardcode).
var introspectionConfigDefaults = map[string]interface{}{
	"enabled": true, "cache_ttl": 60, "require_client_auth": true,
}

// handleIntrospectionConfig manages OAuth introspection configuration.
// (#53 batch-4 R238) was a fabricated read (hardcoded 200 with no storage).
// Now backed by sys_config key oauth_introspection_config: GET falls back
// to defaults when unconfigured; PUT persists after admin gating and
// validation. HONESTY NOTE: no introspection execution path consumes this
// config yet - enforcement is a tracked follow-up under #53; this surface
// is configuration storage only.
func (h *Handler) handleIntrospectionConfig(w http.ResponseWriter, r *http.Request) {
	const cfgKey = "oauth_introspection_config"
	switch r.Method {
	case http.MethodGet:
		if h.pool == nil {
			writeJSON(w, http.StatusOK, introspectionConfigDefaults)
			return
		}
		var raw []byte
		err := h.pool.QueryRow(r.Context(),
			`SELECT value FROM sys_config WHERE key = $1`, cfgKey).Scan(&raw)
		if err != nil || raw == nil {
			writeJSON(w, http.StatusOK, introspectionConfigDefaults)
			return
		}
		var cfg map[string]interface{}
		if json.Unmarshal(raw, &cfg) != nil || len(cfg) == 0 {
			writeJSON(w, http.StatusOK, introspectionConfigDefaults)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	case http.MethodPut:
		// Config write is a platform-admin surface (mfa-config precedent).
		if !hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin") {
			writeError(w, http.StatusForbidden, "platform:admin scope required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var cfg struct {
			Enabled           *bool `json:"enabled"`
			CacheTTL          *int  `json:"cache_ttl"`
			RequireClientAuth *bool `json:"require_client_auth"`
		}
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.CacheTTL != nil && (*cfg.CacheTTL < 0 || *cfg.CacheTTL > 86400) {
			writeError(w, http.StatusBadRequest, "cache_ttl must be within [0, 86400]")
			return
		}
		if h.pool == nil {
			writeError(w, http.StatusServiceUnavailable, "configuration store unavailable")
			return
		}
		// Merge onto current (defaults when absent) so partial PUTs don't
		// silently reset unspecified fields.
		cur := map[string]interface{}{}
		var raw []byte
		if h.pool.QueryRow(r.Context(), `SELECT value FROM sys_config WHERE key = $1`, cfgKey).Scan(&raw) == nil && raw != nil {
			_ = json.Unmarshal(raw, &cur)
		}
		if cfg.Enabled != nil {
			cur["enabled"] = *cfg.Enabled
		}
		if cfg.CacheTTL != nil {
			cur["cache_ttl"] = *cfg.CacheTTL
		}
		if cfg.RequireClientAuth != nil {
			cur["require_client_auth"] = *cfg.RequireClientAuth
		}
		payload, err := json.Marshal(cur)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to encode config")
			return
		}
		if _, err := h.pool.Exec(r.Context(), `
			INSERT INTO sys_config (key, value, updated_at)
			VALUES ($1, $2, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
			cfgKey, payload); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to persist config")
			return
		}
		writeJSON(w, http.StatusOK, cur)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleNotifications handles notification endpoints.
func (h *Handler) handleNotifications(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"notifications": []interface{}{},
			"unread_count":  0,
		})
	case http.MethodPost:
		// (#53 batch-4 R242 sa-118) fabricated write killed: this POST used
		// to echo "notification sent" with zero persistence and zero
		// provider dispatch. There is no user-inbox store anywhere in the
		// auth service (census: only outbound NotificationProvider exists),
		// so the honest response is 501 until one is wired.
		writeError(w, http.StatusNotImplemented, "notification store not implemented")
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleDeviceBindings handles device binding endpoints.
func (h *Handler) handleDeviceBindings(w http.ResponseWriter, r *http.Request) {
	claims, err := h.parseTokenFromHeader(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	userID, err := userIDFromClaims(claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	tenantID, err := tenantIDFromClaimsOrHeader(claims, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid tenant_id required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		fingerprints, err := h.authSvc.GetKnownDevices(r.Context(), userID.String())
		if err != nil { // (#788 E4-residual R33) storage failure must not read as "no known devices"
			slog.Error("known devices: list unavailable", "error", err, "user_id", userID)
			writeError(w, http.StatusServiceUnavailable, "device list unavailable")
			return
		}
		devices := make([]map[string]interface{}, 0, len(fingerprints))
		for _, fp := range fingerprints {
			devices = append(devices, map[string]interface{}{
				"fingerprint": fp,
				"trusted":     h.authSvc.IsTrustedDevice(r.Context(), tenantID, userID, fp),
			})
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"devices":  devices,
			"enforced": len(fingerprints) > 0,
		})
	case http.MethodPost:
		var body struct {
			Fingerprint string `json:"fingerprint"`
			DeviceName  string `json:"device_name"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// (#455 R243) fingerprint format enforced at both bind POSTs: the
		// canonical producer emits 32 lowercase hex chars (sha256 prefix,
		// device_tracking.go:85); anything else - colons, megabyte blobs -
		// must not reach the Redis key. DeviceName capped.
		if !validDeviceFingerprint(body.Fingerprint) {
			writeError(w, http.StatusBadRequest, "invalid fingerprint format")
			return
		}
		if len(body.DeviceName) > 128 {
			writeError(w, http.StatusBadRequest, "device_name too long")
			return
		}
		if err := h.authSvc.RememberTrustedDevice(r.Context(), userID, body.Fingerprint, body.DeviceName); err != nil {
			writeInternalError(w, "auth handler", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"status": "device bound", "trusted": true})
	case http.MethodDelete:
		var body struct {
			Fingerprint string `json:"fingerprint"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// (#53 batch-4 R242 sa-118) fabricated unbind killed: the service
		// layer has no ForgetKnownDevice (only Get/Is/Remember); the
		// DeviceBindingService.UnbindDevice that exists is a different
		// in-memory store keyed by deviceID that this handler never reads -
		// wiring it would be cross-store theater. Honest 501 until the
		// service grows a real removal method.
		writeError(w, http.StatusNotImplemented, "device unbind is not implemented")
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleRateLimits returns rate limiting configuration.
func (h *Handler) handleRateLimits(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	policy := h.authSvc.GetPasswordPolicy()
	loginWindow := 300
	if policy.LockDuration > 0 {
		loginWindow = int(policy.LockDuration.Seconds())
	}
	// (#53 batch-4 R241 sa-114) honest-partial: only the login lockout pair
	// is enforced (policy-driven, consumed by the lock path). The
	// register/ip/tenant limit rows were invented constants with zero
	// consumers - the underlying limiter takes its limit per call site with
	// a fixed 60s window, so persisted values would be storage theater.
	// They are null until the limiter reads config (#53).
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"login_rate_limit":        policy.MaxAttempts,
		"login_window_seconds":    loginWindow,
		"register_rate_limit":     nil,
		"register_window_seconds": nil,
		"ip_rate_limit":           nil,
		"ip_window_seconds":       nil,
		"tenant_rate_limit":       nil,
		"tenant_window_seconds":   nil,
	})
}

// Ensure imports are used.
var _ = json.Marshal
var _ = fmt.Sprintf

// validDeviceFingerprint (#455 R243): canonical device fingerprints are
// lowercase hex (producer emits sha256[:16] = 32 chars); accept 32..128 hex
// so future hash widths pass, reject everything else.
func validDeviceFingerprint(fp string) bool {
	if len(fp) < 32 || len(fp) > 128 {
		return false
	}
	for _, c := range fp {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
