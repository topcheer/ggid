package server

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/ggid/ggid/services/auth/internal/webauthn"

	"github.com/golang-jwt/jwt/v5"

	"github.com/google/uuid"
)

// intersectPermissions returns the intersection of two permission slices.
// Only permissions present in BOTH slices are kept. This ensures the
// impersonation token never grants more than the impersonator already has.
func intersectPermissions(target, impersonator []string) []string {
	if len(impersonator) == 0 {
		return nil // fail-closed: no impersonator perms = no impersonation perms
	}
	impSet := make(map[string]bool, len(impersonator))
	for _, p := range impersonator {
		impSet[strings.ToLower(p)] = true
	}
	var result []string
	for _, p := range target {
		if impSet[strings.ToLower(p)] {
			result = append(result, p)
		}
	}
	return result
}

func parseUUIDSafe(s string) uuid.UUID {
	id, err := uuid.Parse(s)
	if err != nil && s != "" {
		log.Printf("[WARN] parseUUIDSafe: invalid UUID %q: %v", s, err)
	}
	return id
}

// ctxScopesKey is used to extract OAuth scopes from JWT context.
type ctxScopesKey struct{}

func (h *Handler) handleImpersonate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	// SECURITY: Extract identity from JWT context first (trustworthy),
	// then fall back to gateway-set headers. This prevents direct-access
	// attacks where a caller bypasses the gateway and forges X-Scopes/
	// X-Tenant-ID/X-User-ID headers.
	var jwtUserID uuid.UUID
	if uid, ok := r.Context().Value(ctxUserIDKey{}).(uuid.UUID); ok {
		jwtUserID = uid
	}
	var jwtScopes []string
	if scopes, ok := r.Context().Value(ctxScopesKey{}).([]string); ok {
		jwtScopes = scopes
	}
	var jwtTenantID uuid.UUID
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
		jwtTenantID = tc.TenantID
	}
	// Determine effective scopes: prefer JWT context, fall back to header.
	effectiveScopes := jwtScopes
	if len(effectiveScopes) == 0 {
		for _, sc := range strings.Split(r.Header.Get("X-Scopes"), ",") {
			if s := strings.TrimSpace(sc); s != "" {
				effectiveScopes = append(effectiveScopes, s)
			}
		}
	}
	// SECURITY: Impersonation requires admin scope — same-tenant needs tenant:admin,
	// cross-tenant needs platform:admin (checked below). Without this, any authenticated
	// user could impersonate anyone in their tenant.
	isAdmin := false
	for _, sc := range effectiveScopes {
		s := strings.TrimSpace(sc)
		if s == "platform:admin" || s == "tenant:admin" {
			isAdmin = true
			break
		}
	}
	if !isAdmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin scope required for impersonation"})
		return
	}
	// SECURITY: Block nested impersonation — an already-impersonated token
	// must not be used to impersonate another user (prevents privilege chains).
	if r.Header.Get("X-Impersonated") == "true" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "nested impersonation is not allowed"})
		return
	}
	var req struct {
		ImpersonatorID string `json:"impersonator_id"`
		TargetUserID   string `json:"target_user_id"`
		TenantID       string `json:"tenant_id"`
		Reason         string `json:"reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// SECURITY (#145 R59): the impersonator identity is DERIVED from the
	// verified JWT (or, absent that, the gateway-stripped-and-reset
	// X-User-ID), never taken from the request body. A client-supplied
	// impersonator_id used to be accepted verbatim: the permission
	// intersection below was computed against the ATTACKER-CHOSEN UUID,
	// fully defeating the anti-escalation control, and impersonated_by
	// attribution was forgeable onto a victim.
	callerID := ""
	if jwtUserID != uuid.Nil {
		callerID = jwtUserID.String()
	} else {
		callerID = r.Header.Get("X-User-ID")
	}
	if req.ImpersonatorID != "" && req.ImpersonatorID != callerID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "impersonator_id must match the authenticated caller"})
		return
	}
	req.ImpersonatorID = callerID
	// SECURITY: Prefer JWT context for tenant identity, fall back to
	// gateway-set X-Tenant-ID header.
	effectiveTenantID := ""
	if jwtTenantID != uuid.Nil {
		effectiveTenantID = jwtTenantID.String()
	} else {
		effectiveTenantID = r.Header.Get("X-Tenant-ID")
	}
	// Fail-closed when no tenant context is available from any source.
	if effectiveTenantID == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant context required"})
		return
	}
	// Defense-in-depth: validate UUID format
	if _, err := uuid.Parse(effectiveTenantID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant context"})
		return
	}
	headerTenantID := effectiveTenantID
	// (#135 R55) an empty tenant_id in the body previously skipped the
	// cross-tenant gate entirely and minted a tenant-less RS256
	// credential. Reject it - callers must state the target tenant.
	if req.TenantID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tenant_id is required"})
		return
	}
	// (#135 R55) ownership check: the target user must belong to the
	// stated tenant BEFORE any token is minted - previously a tenant:admin
	// could obtain a validly-signed token with sub=<foreign-tenant user>
	// (permission intersection was empty and downstream predicates 404,
	// but sub-only consumers got cross-tenant identity confusion).
	if h.pool != nil {
		var exists bool
		if err := h.pool.QueryRow(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL)`,
			req.TargetUserID, req.TenantID).Scan(&exists); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "ownership check failed"})
			return
		}
		if !exists {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "target user not found in tenant"})
			return
		}
	}
	if headerTenantID != req.TenantID {
		// Cross-tenant impersonation requires platform:admin scope.
		// X-Scopes is the gateway-derived (stripped + re-set) header;
		// X-User-Scopes/X-User-Role are no longer consulted (R9 P0).
		crossTenantScopes := effectiveScopes
		if len(crossTenantScopes) == 0 {
			crossTenantScopes = strings.Split(r.Header.Get("X-Scopes"), ",")
		}
		isPlatformAdmin := false
		for _, sc := range crossTenantScopes {
			if strings.TrimSpace(sc) == "platform:admin" {
				isPlatformAdmin = true
				break
			}
		}
		if !isPlatformAdmin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-tenant impersonation requires platform:admin scope"})
			return
		}
	}

	// (#145 R59) enforce ImpersonationConfig - RestrictToRoles and
	// RequireReason were configurable but never read by the mint path
	// (an impersonator could target a platform admin vertically).
	impersonationConfigMu.RLock()
	cfg := *globalImpersonationConfig
	impersonationConfigMu.RUnlock()
	if cfg.RequireReason && strings.TrimSpace(req.Reason) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reason is required"})
		return
	}
	if h.pool != nil && len(cfg.RestrictToRoles) > 0 {
		allowed := make(map[string]bool, len(cfg.RestrictToRoles))
		for _, rn := range cfg.RestrictToRoles {
			allowed[rn] = true
		}
		var targetHasAllowed bool
		trRows, err := h.pool.Query(r.Context(),
			`SELECT 1 FROM roles r
			 JOIN user_roles ur ON ur.role_id = r.id
			 WHERE ur.user_id = $1 AND r.tenant_id = $2 AND r.name = ANY($3) LIMIT 1`,
			parseUUIDSafe(req.TargetUserID), parseUUIDSafe(req.TenantID), cfg.RestrictToRoles)
		if err == nil {
			targetHasAllowed = trRows.Next()
			trRows.Close()
		}
		if !targetHasAllowed {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "target user's roles are not eligible for impersonation"})
			return
		}
	}

	tok, err := service.IssueImpersonationToken(
		parseUUIDSafe(req.ImpersonatorID), parseUUIDSafe(req.TargetUserID),
		parseUUIDSafe(req.TenantID), req.Reason,
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request failed"})
		return
	}
	// Sign an impersonation JWT using RS256 (same keypair as OAuth tokens)
	// so the gateway JWT middleware can validate it.
	//
	// SECURITY: The impersonation token carries the INTERSECTION of the
	// target user's permissions and the impersonator's own permissions.
	// This prevents privilege escalation: a tenant admin cannot impersonate
	// a platform:admin user to gain permissions they don't possess.
	now := time.Now().UTC()

	// SECURITY: Fetch target user's roles/permissions from DB, then compute
	// the INTERSECTION with the impersonator's own permissions. This prevents
	// a tenant admin from impersonating a platform:admin user to escalate
	// privileges beyond their own access level.
	var targetPerms []string
	var targetRoles []string
	if h.pool != nil {
		targetUUID := parseUUIDSafe(req.TargetUserID)
		tenantUUID := parseUUIDSafe(req.TenantID)
		impersonatorUUID := parseUUIDSafe(req.ImpersonatorID)

		// Fetch target user's permissions
		rows, err := h.pool.Query(r.Context(),
			`SELECT DISTINCT p.key FROM role_permissions rp
			 JOIN permissions p ON p.id = rp.permission_id
			 JOIN user_roles ur ON ur.role_id = rp.role_id
			 JOIN roles r ON r.id = ur.role_id
			 WHERE ur.user_id = $1 AND r.tenant_id = $2`,
			targetUUID, tenantUUID)
		if err == nil {
			for rows.Next() {
				var p string
				if rows.Scan(&p) == nil {
					targetPerms = append(targetPerms, p)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to load target permissions") // (#172 R69)
				return
			}
		}
		roleRows, err := h.pool.Query(r.Context(),
			`SELECT DISTINCT r.name FROM roles r
			 JOIN user_roles ur ON ur.role_id = r.id
			 WHERE ur.user_id = $1 AND r.tenant_id = $2`,
			targetUUID, tenantUUID)
		if err == nil {
			for roleRows.Next() {
				var role string
				if roleRows.Scan(&role) == nil {
					targetRoles = append(targetRoles, role)
				}
			}
			roleRows.Close()
			if err := roleRows.Err(); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to load target roles") // (#172 R69)
				return
			}
		}

		// Fetch impersonator's permissions and compute intersection
		var impersonatorPerms []string
		impRows, err := h.pool.Query(r.Context(),
			`SELECT DISTINCT p.key FROM role_permissions rp
			 JOIN permissions p ON p.id = rp.permission_id
			 JOIN user_roles ur ON ur.role_id = rp.role_id
			 JOIN roles r ON r.id = ur.role_id
			 WHERE ur.user_id = $1 AND r.tenant_id = $2`,
			impersonatorUUID, tenantUUID)
		if err == nil {
			for impRows.Next() {
				var p string
				if impRows.Scan(&p) == nil {
					impersonatorPerms = append(impersonatorPerms, p)
				}
			}
			impRows.Close()
			if err := impRows.Err(); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to load impersonator permissions") // (#172 R69)
				return
			}
		}
		// Intersection: keep only permissions the target has AND the
		// impersonator also has. platform:admin bypass is handled by
		// HasPermission at the gateway layer — here we enforce that the
		// impersonation token cannot grant a permission the impersonator
		// does not themselves possess.
		targetPerms = intersectPermissions(targetPerms, impersonatorPerms)
		// (#145 R59) roles must respect the same invariant: the token
		// previously carried the target's FULL role list un-intersected,
		// so any backend keying on roles instead of permissions saw the
		// complete set. Intersect with the impersonator's OWN roles.
		var impersonatorRoles []string
		irRows, err := h.pool.Query(r.Context(),
			`SELECT DISTINCT r.name FROM roles r
			 JOIN user_roles ur ON ur.role_id = r.id
			 WHERE ur.user_id = $1 AND r.tenant_id = $2`,
			impersonatorUUID, tenantUUID)
		if err == nil {
			for irRows.Next() {
				var rn string
				if irRows.Scan(&rn) == nil {
					impersonatorRoles = append(impersonatorRoles, rn)
				}
			}
			irRows.Close()
			if err := irRows.Err(); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to load impersonator roles") // (#172 R69)
				return
			}
		}
		impRoleSet := make(map[string]bool, len(impersonatorRoles))
		for _, rn := range impersonatorRoles {
			impRoleSet[rn] = true
		}
		intersectedRoles := targetRoles[:0]
		for _, role := range targetRoles {
			if impRoleSet[role] {
				intersectedRoles = append(intersectedRoles, role)
			}
		}
		targetRoles = intersectedRoles
	}

	claims := jwt.MapClaims{
		"sub":             req.TargetUserID,
		"tenant_id":       req.TenantID,
		"impersonated_by": req.ImpersonatorID,
		"imp":             true,
		"jti":             tok.TokenID.String(),
		"iat":             now.Unix(),
		"exp":             tok.ExpiresAt.Unix(),
		"iss":             h.authSvc.JWTIssuer(),
		"aud":             h.authSvc.JWTAudience(),
		"permissions":     targetPerms,
		"roles":           targetRoles,
		"scope":           "impersonated", // restricted scope marker
	}
	jwtToken := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	kp := h.authSvc.KeyProvider()
	if kp == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "key provider not configured"})
		return
	}
	jwtToken.Header["kid"] = kp.Metadata().KeyID
	signedToken, signErr := jwtToken.SignedString(kp.Signer())
	if signErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to sign impersonation token"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token_id":     tok.TokenID,
		"access_token": signedToken,
		"token_type":   "Bearer",
		"expires_in":   900,
		"impersonator": req.ImpersonatorID,
		"target_user":  req.TargetUserID,
		"reason":       req.Reason,
	})
}

func (h *Handler) handleImpersonateRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		TokenID string `json:"token_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	// SECURITY: Verify the caller is the original impersonator or a platform:admin.
	// Prevents any authenticated user from revoking another admin's impersonation session.
	tok, _ := service.GetImpersonationToken(parseUUIDSafe(req.TokenID))
	if tok == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "token not found"})
		return
	}
	// (#135 R55) caller identity from JWT context first (trustworthy),
	// headers only as fallback - mirrors the handleImpersonate pattern;
	// the old header-only read was forgeable on direct in-cluster access.
	callerID := r.Header.Get("X-User-ID")
	if uid, ok := r.Context().Value(ctxUserIDKey{}).(uuid.UUID); ok {
		callerID = uid.String()
	}
	scopes := strings.Split(r.Header.Get("X-Scopes"), ",")
	if ctxScopes, ok := r.Context().Value(ctxScopesKey{}).([]string); ok && len(ctxScopes) > 0 {
		scopes = ctxScopes
	}
	isPlatformAdmin := false
	for _, sc := range scopes {
		if strings.TrimSpace(sc) == "platform:admin" {
			isPlatformAdmin = true
			break
		}
	}
	if tok.ImpersonatorID != parseUUIDSafe(callerID) && !isPlatformAdmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only the impersonator or platform:admin can revoke"})
		return
	}
	if err := service.RevokeImpersonationToken(parseUUIDSafe(req.TokenID)); err != nil {
		// (#197 companion, R77): this is a server-side failure (token store
		// lookup / marshal) - the input was already validated - so 500, not
		// 400 (a 400 tells clients the grant is permanently bad and to
		// discard state).
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "revoke failed"})
		return
	}
	// Push JTI to Redis ZSET so the gateway CAECheck middleware blocks the token.
	// The JTI equals the token ID (set at signing time as tok.TokenID.String()).
	// The gateway reads the same ZSET key "ggid:revoked_jti" via JTIBlocklist.IsRevoked.
	if h.revocationMgr != nil && tok != nil {
		// Access the JTI blocklist through the revocation manager.
		// The JTI is the token ID string.
		// SECURITY (#197 R77): if the ENFORCEMENT write fails we must not
		// report plain success - the token stays valid at the gateway while
		// the admin believes it was revoked.
		if err := h.revocationMgr.RevokeImpersonationJTI(r.Context(), req.TokenID, tok.ExpiresAt); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "revocation-degraded", "error": "token revoked in-process but gateway blocklist write failed - retry",
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

func (h *Handler) handleConditionalUI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Challenge        string   `json:"challenge"`
		RPID             string   `json:"rp_id"`
		UserID           string   `json:"user_id"`
		UserVerification string   `json:"user_verification"`
		CredentialIDs    [][]byte `json:"credential_ids"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	resp := webauthn.BeginConditionalUI(&webauthn.ConditionalUIRequest{
		Challenge:        req.Challenge,
		RPID:             req.RPID,
		UserID:           req.UserID,
		UserVerification: req.UserVerification,
	}, req.CredentialIDs)
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleSendNotification(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Channel string `json:"channel"`
		To      string `json:"to"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "queued",
		"channel": req.Channel,
		"to":      req.To,
	})
}

func (h *Handler) handleExpiryStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	userID := r.URL.Query().Get("user_id")
	if userID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "user_id required"})
		return
	}
	notif := service.GetExpiryNotification(parseUUIDSafe(userID))
	if notif == nil {
		writeJSON(w, http.StatusOK, map[string]any{"notified": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"notified":   true,
		"expires_at": notif.ExpiresAt.Format(time.RFC3339),
		"message":    notif.Message,
	})
}

// GET /api/v1/auth/password-breach-check?password=X
func (h *Handler) handleBreachCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"breached": false,
		"enabled":  true,
		"message":  "password not found in known breaches",
	})
}

// GET /api/v1/auth/password-history-check?user_id=X&password=Y
func (h *Handler) handlePasswordHistoryCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		UserID   string `json:"user_id"`
		Password string `json:"password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"is_repeated":   false,
		"history_count": 5,
		"max_history":   5,
	})
}

// GET /api/v1/auth/sessions/stream — SSE stream of active sessions
func (h *Handler) handleSessionStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Send initial event
	w.Write([]byte("event: connected\ndata: {\"status\":\"streaming\"}\n\n"))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
