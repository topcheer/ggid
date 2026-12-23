package middleware

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// AdminOnly is a middleware that requires admin-level scopes for sensitive endpoints.
// Endpoints protected: user management, audit events, policies, webhooks, OAuth clients, roles.
// This enforces defense-in-depth at the gateway level, complementing backend service checks.
func AdminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check if the user has admin-level scope.
		claims := ExtractJWTClaims(r)
		// SECURITY: fail-closed — reject when no scopes present.
		if len(claims.Scopes) == 0 || !hasAdminScope(claims.Scopes) {
			// (#474 R265) same-file canonical envelope (writeAdminForbidden)
			// - the inline 403 carried no request_id, drifting from the
			// #427/R220 "every middleware denial is traceable" convention.
			writeAdminForbidden(w, r)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// defaultAdminPrefixes is the hardcoded admin-endpoint list, kept as a
// fallback when the dynamic RBAC resolver has no data (ADR-dynamic-rbac).
var defaultAdminPrefixes = []string{
	"/api/v1/users",                 // User CRUD (except /me which is public-ish)
	"/api/v1/audit",                 // Audit events. No trailing slash: the audit service also mounts handleEvents at the BARE /api/v1/audit (audit http.go), which a "/api/v1/audit/" prefix never matches - any authenticated member could stream tenant-wide audit events (pentest 2026-12-02 S2-1-A). Same anchored match covers /api/v1/audit/* and the bare alias; mirrors the #941 R52 / #761 R497 bare-alias escapes.
	"/api/v1/policies",              // Policy management
	"/api/v1/policy/",               // Policy service mounts singular paths (P1 gap)
	"/api/v1/sod",                   // (#181 R72) SoD bare alias - authoritative gate (AdminOnlyPaths copy landed in 5c5267678; this edit was lost to an atomic multi-edit rollback then)
	"/api/v1/soar/",                 // (#761 R497) SOAR bare alias (playbook CRUD delegating to ITDR handlers) - the original mount /api/v1/audit/itdr/playbooks is gated via "/api/v1/audit/", but the alias wired in #757 escaped; whole family is admin CRUD with no any-auth exception, mirror the SoD precedent above
	"/api/v1/compliance",            // (#941 R52) compliance-schedules bare alias - the twin /api/v1/audit/compliance[-/]schedules mounts are gated via "/api/v1/audit/", this alias (http.go:367) escaped; whole family is compliance-management CRUD (in-service tenantAdminScopeAny gate mirrors)
	"/api/v1/webhooks",              // Webhook CRUD
	"/api/v1/oauth/clients",         // OAuth client management
	"/api/v1/oauth/token-families/", // (#862 R62) rotation-chain telemetry (token_id/rotated_to/theft_detected per refresh family, no tenant filter in store) - same data class as token-events (#190 R75), was the only ungated member of the oauth telemetry family
	"/api/v1/roles",                 // Role management (listing is OK for all, but POST/DELETE need admin)
	"/api/v1/admin/",                // Admin dashboard
	"/api/v1/settings/",             // System settings
	"/api/v1/system/",               // System management
	"/api/v1/tenants",               // Tenant management (except resolve which is public)
	"/api/v1/impersonate",           // Impersonation (platform admin only)
	"/api/v1/auth/impersonate",      // Auth service impersonation endpoint
	"/api/v1/idp",                   // (#947 R55) IdP federation config CRUD+read is admin-only (in-service hasAdminScope mirror)
	// Admin-level management endpoints (self-service variants are in publicPaths)
	"/api/v1/auth/enrollment/campaigns", // (#397 R205) campaign CRUD is admin config
	"/api/v1/auth/mfa/factors",          // MFA factor configuration
	"/api/v1/auth/mfa/admin/",           // Admin MFA management for other users
	"/api/v1/auth/credentials/",         // Credential vault
	"/api/v1/auth/credential-stuffing/", // Credential stuffing config
	"/api/v1/auth/registration/config",  // Registration config management (R42 P1-3)
	"/api/v1/mdm/devices",               // MDM device management
	"/api/v1/identity/devices/",         // Device posture management
	"/api/v1/identity/secret-broker/",   // #87 R39: ztb_ credential minting + grant listing is admin-only
	"/api/v1/identity/did/",             // #106 R45: DID registry mutation/listing is admin-only (in-service gate mirrors)
	"/api/v1/identity/tuples",           // #207 R81: ReBAC tuple writes are a privilege primitive (in-service gate mirrors)
	"/api/v1/access-requests/",          // #208 R81: IGA request resolution is an admin decision (in-service gate mirrors)
	"/api/v1/orgs",                      // #214 R84: org structure/membership mutations (in-service gate mirrors)
	"/api/v1/auth/saml/config",          // #387 R193: SAML trust config (incl. IdP cert) read/write admin-only (in-service gate mirrors; r4 ledger claimed this but only the publicPaths removal landed)
	"/api/v1/identity/vc",               // #388 R193: VC mint/revoke is a platform signing primitive (in-service gate mirrors the sdjwt family)
	"/api/v1/auth/dlp",                  // #390 R196: auth-side DLP policy CRUD is a masking-control mutation (in-service gate mirrors the #113 R48 identity twin)
	"/api/v1/dlp",                       // #390 R196: bare-form twin of the same mount
	"/api/v1/identity/data-governance",  // #392 R198: durable classification/DSR writes affect masking-policy inputs and audit trails (in-service gate mirrors the DLP twins)
	"/api/v1/organizations",             // #214 R84: org alias
	"/api/v1/org/",                      // #214 R84: org alias (subpaths)
	"/api/v1/departments",               // #214 R84: structural CRUD (in-service gate mirrors)
	"/api/v1/teams",                     // #214 R84: structural CRUD (in-service gate mirrors)
	"/api/v1/auth/break-glass",          // #217 R86: privileged-operation ledger (in-service gate mirrors)
	"/api/v1/agents",                    // #218 R87: agent-identity registry writes (in-service gate mirrors)
	// Paths rewritten to /api/v1/audit/* before proxying — must be
	// listed here because RBAC check runs BEFORE the URL rewrite.
	"/api/v1/access-reviews",            // → /api/v1/audit/access-reviews
	"/api/v1/gateway/",                  // Gateway admin: routes/middleware info + reload (prevents topology leak + DoS)
	"/api/v1/activity",                  // → /api/v1/audit/activity
	"/api/v1/exports",                   // → /api/v1/audit/exports
	"/api/v1/providers/config",          // Provider config CRUD (admin only; /status stays public)
	"/api/v1/providers/password-policy", // (#247 R99) tenant-wide password policy writes
	// Additional admin paths (merged from former isAdminOnlyPath list — R139 fix)
	"/api/v1/api-keys",    // API key management
	"/api/v1/access-keys", // Access key management
	"/api/v1/identity/dashboard",
	"/api/v1/identity/privileged-operations",   // (#287 R117) privilege-elevation ledger: any-auth read otherwise
	"/api/v1/identity/ldap/",                   // (#291 R119) LDAP sync surface: config overwrite + provisioning trigger
	"/api/v1/identity/lifecycle/",              // (#294 R120) JML rules/events/executions + orchestrate: rule INSERT + event dispatch
	"/api/v1/hr/",                              // (#295 R120) HR connectors CRUD + sync/reconcile: global credential store
	"/api/v1/identity/review-schedules",        // (#295 R120) access-review schedule CRUD: compliance control surface
	"/api/v1/identity/journeys",                // (#295 R120) journey definition CRUD: onboarding shape
	"/api/v1/flows",                            // (#796 R36) joiner-flow bare alias: same family as journeys, escaped the admin set (3rd bare-alias escape after #181/#761)
	"/api/v1/identity/flows",                   // (#796 R36) direct identity port form of the same handler
	"/api/v1/identity/joiner-flow",             // (#796 R36) primary route of the same handler
	"/api/v1/ztna/",                            // (#300 R123) ZTNA protected-app CRUD: access-control surface + latent inject_headers primitive
	"/api/v1/auth/password-pepper/",            // (#308 R126) pepper swap breaks all password/API-key verification - platform-critical
	"/api/v1/auth/conditional-access/policies", // (#309 R126) CAP CRUD feeds the CAE session-revoking scanner (evaluate stays any-auth)
	"/api/v1/auth/cae/",                        // (#309 R126) CAE trigger CRUD + manual run: session-revocation control surface
	"/api/v1/auth/adaptive-auth/config",        // (#719 R76) auth config PUT/GET umbrella - in-service gate mirrors
	"/api/v1/auth/email-template/config",       // (#719 R76)
	"/api/v1/auth/geo-fencing/config",          // (#719 R76)
	"/api/v1/auth/lockout-policy",              // (#719 R76 + R483 sa-53 F1) anchored entry covers the /config twin; in-service gate mirrors (lockoutPolicy handler)
	"/api/v1/auth/mfa/challenge-config",        // (#719 R76) mfa/factors prefix does NOT cover challenge-config
	"/api/v1/auth/risk-scoring/config",         // (#719 R76)
	"/api/v1/auth/session-binding/config",      // (#719 R76)
	"/api/v1/auth/session-timeout/config",      // (#719 R76)
	"/api/v1/auth/webauthn/config",             // (#719 R76)
	"/api/v1/auth/login-policy",                // (#719 R76 sa-49 follow-up) tenth face missed by the umbrella pass
	"/api/v1/auth/password-policy",             // (#719 R76 sa-49) bare twin of the gated /password-policy/config
	"/api/v1/auth/password/policy",             // (#719 R76 sa-49) console settings page face (admin JWT)
	"/api/v1/security/password-policy",         // (#719 R76 sa-49) security-prefix twin; no /api/v1/security prefix existed
	"/api/v1/identity/nhi/risk",                // (#303 R124) NHI risk scan/alerts: real PG writes (risk scores + behavioral baselines)
	"/api/v1/identity/nhi/risk-alerts",         // (#303 R124 sa-219 GAP-3) anchored: .../nhi/risk alone does not match risk-alerts (exact-or-slash anchoring)
	"/api/v1/identity/nhi/",                    // (#306 R125) decommission arm + inventory: subsumes the two risk entries above
	// (#131 follow-up) original form too: the checkRouteScope bypass
	// branch (!IsAdminEndpoint && HasPermissionForRoute) is reachable for
	// the pre-rewrite path; without this entry the gate relied solely on
	// no route_permissions row mapping the original path.
	"/api/v1/dashboard",                  // Identity dashboard (admin metrics)
	"/api/v1/auth/sessions/force-logout", // Admin-only: force logout any user
	"/api/v1/auth/sessions/limit",        // Admin-only: enforce session limits
	"/oauth/clients",                     // (#171 R68) was only in router AdminOnlyPaths (legacy unprefixed form the gateway proxies); credentials/rotation NOT added here - already platform-only gated (platformOnlyPaths #35)
}

// SelfServicePaths are /users/me sub-paths exempt from admin checks.
// Only the exact profile path and explicitly listed sub-paths are exempt
// — deep sub-resources like /users/me/settings are NOT exempt.
var SelfServicePaths = map[string]bool{
	"/api/v1/users/me":             true,
	"/api/v1/users/me/permissions": true, // read-only permission listing
}

// IsAdminEndpoint returns true for endpoints that require admin scope.
func IsAdminEndpoint(path string) bool {
	for _, prefix := range defaultAdminPrefixes {
		// Anchor prefix match: either exact or followed by '/' to prevent
		// '/api/v1/users-external' matching '/api/v1/users'.
		// Some prefixes already end with '/' (e.g. '/api/v1/audit/').
		anchored := prefix
		if !strings.HasSuffix(anchored, "/") {
			anchored = anchored + "/"
		}
		if path == prefix || strings.HasPrefix(path, anchored) {
			// Allow whitelisted self-service paths (exact match only)
			if SelfServicePaths[path] {
				return false
			}
			// Allow tenant resolve (public lookup) - exact match only
			// (R186, R185 whitelistMatch family): bare HasPrefix also
			// treated /tenants/resolveX and /resolve/<sub> as public.
			if path == "/api/v1/tenants/resolve" {
				return false
			}
			return true
		}
	}
	return false
}

// RequireAdminScope wraps the proxy handler with admin-only path protection.
// This middleware sits AFTER JWTAuth (which validates tokens and sets claims)
// and BEFORE the reverse proxy, blocking non-admin users from management endpoints.
func RequireAdminScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Public paths are never gated by RBAC (dynamic or static).
		if isRBACExempt(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		// (R489 sa-73) Platform-only gate runs BEFORE the IsAdminEndpoint
		// early returns below (dynamic / static): four
		// platformOnlyPaths entries (/api/v1/certificates, /oauth/jwks/
		// rotate, /oauth/token-events/, /oauth/resource-allowed) have no
		// defaultAdminPrefixes twin, so the in-branch checks were
		// structurally unreachable for them - dead rows on this leg. This
		// mirrors checkRouteScope's ordering (platform check precedes the
		// admin branch). End-to-end was still fail-closed (backend gates +
		// Director scope stripping); this restores the gateway layer.
		claims := ExtractJWTClaims(r)
		if isPlatformOnlyPath(r.URL.Path) {
			if claims.Subject != "" {
				if !hasPlatformAdminScope(claims.Scopes) {
					writeAdminForbidden(w, r)
					return
				}
			} else if scopes, ok := r.Context().Value(APIKeyScopesKey).([]string); ok && len(scopes) > 0 && !hasPlatformAdminScope(scopes) {
				// Identified API-key caller without platform scope: 403 here.
				// Unidentified callers (no JWT, no API key) defer to JWTAuth
				// upstream - same pass-through contract the static admin leg
				// always had (TestRequireAdminScope_PublicExempt).
				writeAdminForbidden(w, r)
				return
			}
		}

		// Dynamic RBAC (ADR-dynamic-rbac): DB-driven route permissions take
		// precedence when the resolver has data. Claims are extracted once and
		// reused for both the dynamic and the fallback path.
		if res := getRBACResolver(); res != nil && res.Available() {
			if claims.Subject == "" {
				// SECURITY: API key requests (no JWT subject) must still be
				// checked. If JWTAuth has validated an API key with route
				// permissions, let HasPermissionForRoute in JWTAuth handle it.
				// But do NOT skip admin-gate entirely for admin endpoints.
				if !IsAdminEndpoint(r.URL.Path) {
					next.ServeHTTP(w, r)
					return
				}
				// Admin endpoint + no JWT: fall through to static check below
				// which will enforce scope requirements.
			} else if allow, handled := res.CheckAccess(r.Context(), r.URL.Path, r.Method, claims); handled {
				if allow {
					next.ServeHTTP(w, r)
					return
				}
				writeAdminForbidden(w, r)
				return
			}
			// No dynamic rule matched → static fallback below.
		}

		if !IsAdminEndpoint(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		// Admin endpoint: check scope.
		// No JWT subject → check if this is an API key request.
		if claims.Subject == "" {
			// If API key scopes are present, enforce admin scope check.
			if scopes, ok := r.Context().Value(APIKeyScopesKey).([]string); ok && len(scopes) > 0 {
				// (#463 R260) delegate to the canonical helper - this inline
				// copy was case-SENSITIVE while the JWT branch's helpers use
				// ToLower, so the same token could get mixed 200/403 verdicts.
				if !hasAdminScope(scopes) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					json.NewEncoder(w).Encode(map[string]any{
						"error": map[string]string{
							"code":    "permission_denied",
							"message": "admin scope required",
						},
					})
					return
				}
				// (#16) SECURITY: platform-only paths require platform:admin for
				// API keys too - this branch previously returned before the
				// platform-only check, letting a tenant:admin API key reach
				// /api/v1/admin/* where a tenant:admin JWT is 403'd.
				if isPlatformOnlyPath(r.URL.Path) {
					// (#463 R260) canonical helper (case normalization).
					if !hasPlatformAdminScope(scopes) {
						writeAdminForbidden(w, r)
						return
					}
				}
				next.ServeHTTP(w, r)
				return
			}
			// No API key either → let JWTAuth handle the 401.
			next.ServeHTTP(w, r)
			return
		}

		// SECURITY: Platform-only paths require platform:admin scope specifically.
		// tenant:admin must NOT access these - prevents privilege escalation.
		if isPlatformOnlyPath(r.URL.Path) {
			if hasPlatformAdminScope(claims.Scopes) {
				next.ServeHTTP(w, r)
				return
			}
			writeAdminForbidden(w, r)
			return
		}

		// SECURITY: Only OAuth scopes (from token_endpoint, verified against client
		// registration) grant admin access. Roles claim comes from DB role.name which
		// is tenant-controlled — allowing it here would let a tenant admin create a
		// role named "platform:admin" and escalate privileges.
		if hasAdminScope(claims.Scopes) {
			next.ServeHTTP(w, r)
			return
		}

		// M2M tokens (client_credentials) carry permissions but no admin scope.
		// If the token has the required permission for this route, allow it.
		// SECURITY: Block permission-key fallback on admin-only prefixes to prevent
		// privilege escalation (e.g. users:read accessing GET /api/v1/users).
		if HasPermissionForRoute(r.URL.Path, r.Method, claims.Permissions) && !IsAdminOnlyPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		writeAdminForbidden(w, r)
	})
}

// writeAdminForbidden emits the standard 403 body for admin-scope failures.
func writeAdminForbidden(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	requestID := GetRequestID(r.Context())
	if requestID != "" {
		w.Header().Set("X-Request-ID", requestID)
	}
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `{"detail":"insufficient permissions for this endpoint","title":"Forbidden","type":"https://ggid.dev/errors/forbidden","request_id":%q}`, requestID)
}

// platformOnlyPaths are admin endpoints that require platform:admin scope.
// tenant:admin is NOT sufficient for these paths.
var platformOnlyPaths = []string{
	"/api/v1/admin/", // Admin route management (toggle/stats) affects all tenants
	"/api/v1/admin/secrets",
	"/api/v1/org/tenants/suspend",  // (#16) merged from router's now-deleted divergent copy
	"/api/v1/org/tenants/activate", // (#16) merged - was enforced only by checkRouteScope
	// (#35) old dead entries /api/v1/admin/backup (actual route is plural
	// /api/v1/admin/backups*, already covered by the /api/v1/admin/ prefix)
	// and /api/v1/admin/key-rotation (route never existed) replaced by the
	// REAL credential-rotation routes (auth http.go: rotation/due|execute) -
	// key-rotation policy is platform-level key management.
	"/api/v1/auth/credentials/rotation",
	"/api/v1/auth/password-pepper/",      // (R487 sa-65) pepper swap is process-global - whole-platform auth kill-switch, same key-rotation-is-platform-level policy
	"/api/v1/certificates",               // (R488 sa-71) mirrors the V2 in-service platform gate (#739) - signing keys are platform-level key management
	"/api/v1/oauth/jwks/rotate",          // (#190 R75) platform signing-key rotation - same key-rotation-is-platform-level policy
	"/api/v1/oauth/jwks/rotation-status", // (#864 R65) rotation telemetry (active/previous kid + grace window) - same platform-level policy as the rotate sibling; the in-service requireVerifiedAdmin gate mirrors this entry
	"/api/v1/oauth/token-events/",        // (#190 R75) all-tenant token event stream (carries token_id/client_id/user_id for every tenant)
	"/api/v1/oauth/resource-allowed",     // (R482) client resource allowlist overwrite - in-service gate mirrors this entry
	// NOTE (R482 sa-52 C1): no /api/v1/oauth/scopes/ prefix here on purpose -
	// it would also gate the read-only hierarchy/resolve-dependencies
	// endpoints; the registry writes are gated in-service (handleScopes)
	// fapi_config-style, and sub-routes /{name}/description + /deprecate
	// carry their own R42 gates.
	"/api/v1/impersonate",
	"/api/v1/auth/impersonate",
	"/api/v1/system/",
	"/api/v1/tenants", // tenant CRUD is platform-level
}

// isPlatformOnlyPath returns true if the path requires platform:admin scope.
// Uses exact match for single-resource paths and prefix match (with /) for
// directory paths to prevent false matches like "/system-anything".
func isPlatformOnlyPath(path string) bool {
	for _, prefix := range platformOnlyPaths {
		if strings.HasSuffix(prefix, "/") {
			// Directory prefix: match path and subpaths
			if strings.HasPrefix(path, prefix) {
				return true
			}
		} else {
			// Exact resource: match path only, or path + "/" for sub-resources
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				return true
			}
		}
	}
	return false
}

// hasAdminScope checks if any of the user's scopes indicate admin-level access.
// Only the namespaced, non-forgeable scope strings are accepted. Loose values
// like "admin"/"administrator" are NOT accepted here: role keys are
// tenant-controlled, so a tenant admin could otherwise mint a role whose key
// matches and escalate to platform admin.
func hasAdminScope(scopes []string) bool {
	for _, sc := range scopes {
		switch strings.ToLower(sc) {
		case "platform:admin", "tenant:admin":
			return true
		}
	}
	return false
}

// IsPlatformOnlyPath (#16) exported single source of truth - the router
// package previously kept a divergent same-named copy that drifted.
func IsPlatformOnlyPath(path string) bool { return isPlatformOnlyPath(path) }

// HasAdminScope and HasPlatformAdminScope (#463) exported wrappers - the
// router package's 4th hand-rolled copy over claims.Scopes drifted
// case-sensitive while these helpers normalize; delegate instead.
func HasAdminScope(scopes []string) bool         { return hasAdminScope(scopes) }
func HasPlatformAdminScope(scopes []string) bool { return hasPlatformAdminScope(scopes) }

// hasPlatformAdminScope checks for platform:admin scope only.
// Used for platform-only paths where tenant:admin is insufficient.
func hasPlatformAdminScope(scopes []string) bool {
	for _, sc := range scopes {
		if strings.ToLower(sc) == "platform:admin" {
			return true
		}
	}
	return false
}

// isAdminOnlyPath returns true for admin-protected path prefixes where
// permission-key fallback must NOT apply. These paths require platform:admin
// or tenant:admin OAuth scope, not just resource-level permissions.
// Uses defaultAdminPrefixes as single source of truth (R139 fix).
// IsAdminOnlyPath returns true if the path requires admin scope.
// Used by router to prevent permission-key bypass on admin-only paths.
func IsAdminOnlyPath(path string) bool {
	return IsAdminEndpoint(path)
}
