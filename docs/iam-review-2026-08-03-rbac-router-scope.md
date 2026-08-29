# RBAC / Permission Review — router gates, tenant isolation, OAuth scope, SAML IdP

Baseline: commit 6ef780b02 (working tree). Scope: gateway router/middleware, oauth grants, SAML IdP, pkg/rbac.

## P1-1 Dynamic RBAC rule-1 superuser bypass overrides platform-only paths (three-way gate inconsistency)

- `services/gateway/internal/middleware/rbac_dynamic.go:355` — `CheckAccess` rule 1: `if hasAdminScope(claims.Scopes) { return true, true }`, and `hasAdminScope` (`rbac.go:257-265`) accepts **either** `tenant:admin` **or** `platform:admin`.
- `services/gateway/internal/middleware/rbac.go:221-230` — static `platformOnlyPaths` declares `/api/v1/admin/`, `/api/v1/admin/secrets`, `/api/v1/admin/backup`, `/api/v1/admin/key-rotation`, `/api/v1/impersonate`, `/api/v1/auth/impersonate`, `/api/v1/system/`, `/api/v1/tenants` as platform:admin-only ("tenant:admin is NOT sufficient").
- The static platform-only enforcement (`rbac.go:177-184`, `isPlatformOnlyPath`) is only reached in the **fallback** branch (`RequireAdminScope` `rbac.go:116-137`): whenever the dynamic resolver is Available (wired unconditionally in `services/gateway/cmd/main.go:144-145`) and the JWT has a subject, `CheckAccess` returns `handled=true` for **every** request carrying any admin scope — the platform-only list is never consulted.
- Result: a `tenant:admin` token passes the gateway middleware for all middleware-platformOnly paths. The router's own `checkRouteScope` (`router.go:895-935`) re-checks only its separate list; `/api/v1/admin/secrets`, `/api/v1/admin/backup`, `/api/v1/admin/key-rotation`, `/api/v1/impersonate`, `/api/v1/auth/impersonate`, and `GET /api/v1/tenants[/{id}]` are **not** in the router platformOnly list, so only backend services remain as the gate.
- Backend reality: auth impersonation (`wiring_handlers.go:78-90`) intentionally allows `tenant:admin` for same-tenant impersonation — so the *middleware* platform-only list, the *dynamic* any-admin rule, and the *backend* design contradict each other. Fix: enforce `isPlatformOnlyPath` before the dynamic resolver's superuser bypass (or move rule 1 after a platform-only check).

## P1-2 Impersonation: client-controlled `impersonator_id` defeats the permission intersection

- `services/auth/internal/server/wiring_handlers.go:109-117` — `req.ImpersonatorID` comes from the request body; JWT identity is only used **when the body omits it** (`if req.ImpersonatorID == ""`).
- `wiring_handlers.go:223-241` — the issued token's permissions are the intersection of the target's DB permissions with the **claimed** impersonator's DB permissions (`WHERE ur.user_id = $1` = `impersonatorUUID` from the body).
- Bypass: a `tenant:admin` caller with few permissions supplies `impersonator_id` of another powerful user in the same tenant; the minted token (sub = target, `permissions` = target ∩ claimed-impersonator) can carry permissions far exceeding the caller's own — the exact escalation the intersection was built to prevent. `impersonated_by` is also attacker-chosen, corrupting the audit trail.
- Fix: always override `req.ImpersonatorID` with the verified JWT subject.

## P1-3 Password grant echoes requested scope without client-scope intersection

- `services/oauth/internal/service/grant_password.go:164` — `filterSafeScopes(req.Scope)` only strips `admin`/`platform:*`/`tenant:*`; the remaining client-requested scopes are minted verbatim into the token `scope` claim (`grant_password.go:181,197`).
- Contrast: authorization_code grant intersects requested scopes with the client's registered scopes (`grant_authorization_code.go:71-74`, `intersectScopes`).
- A client registered with `profile` can request arbitrary other scopes (e.g. `email payments`) and receive them. Gateway admin gates are safe (filtered), but any resource server honoring `scope` over-grants. Fix: apply the same `intersectScopes(req.Scope, client.Scopes)` in the password grant (client is already loaded at `grant_password.go:31`).

## P2-1 SAML IdP SSO: any authenticated user may mint an assertion for any registered SP

- `services/oauth/internal/server/server.go:1691-1704` — the only SP-side gate is `validateSPRegistration` (entityID+ACS in the DBA-managed registry); there is no check that the token's tenant/user is authorized for that SP.
- SP registration is DBA-only SQL, so this is plausibly by design (registry = trust list), but a tenant-B user can SSO into a tenant-A SP. If per-tenant SP assignment is ever expected, tenant-scope `validateSPRegistration` against the caller's `tenant_id` claim.

## P2-2 Identity impersonation cross-tenant check trusts X-Scopes header fallback

- `services/identity/internal/server/impersonation_handler.go:75-79` — platform:admin decision reads `r.Header.Get("X-Scopes")`. Gateway strips/re-sets this header (`jwt_claims.go:154-175`), but if the identity port is directly reachable this is forgeable. (Auth service's own handler at `wiring_handlers.go:55-90` correctly prefers JWT context — mirror that pattern.)

## P2-3 SelfServicePaths is a 2-entry exact-match list

- `services/gateway/internal/middleware/rbac.go:71-74` — only `/api/v1/users/me` and `/api/v1/users/me/permissions` are exempt; deeper self-service subpaths (e.g. `/api/v1/users/me/sessions`) are admin-gated (fail-closed). Not a bypass — a hardening/functional gap; add known self-service subpaths explicitly.

## Verified clean

1. **No dual-gate AdminOnly∩platformOnly contradiction of the #9 kind remains**: `AdminOnlyPaths` (router.go:820-830) no longer contains `/api/v1/tenants`; `checkRouteScope` accepts tenant:admin for admin paths and platform:admin for platform paths correctly (router.go:895-935). The remaining contradiction is middleware-static vs dynamic (P1-1 above).
2. **RLS tenant binding (Q2)**: every `SET app.tenant_id` / `set_config('app.tenant_id')` site binds a verified-claims or tx-scoped tenant: gateway `integration_handlers.go:533` uses `middleware.ExtractJWTClaims(r).TenantID` (signature-verified, `jwt_claims.go:34-44`, fail-closed); identity/oauth/auth repos bind the request-scoped tenant from JWT context. `grant_password.go:212`'s `set_config` on a pool Exec is a no-op hygiene oddity (not a binding of client input to an authenticated session). The token endpoint's `X-Tenant-ID` (server.go:~515) is client-supplied but only selects the login tenant; user auth is scoped to it.
3. **Route-prefix bypass (Q4)**: `HasPermissionForRoute` (`rbac_dynamic.go:468`) anchors at segment boundaries (`path == prefix || HasPrefix(path, prefix+"/")`); trailing slash and case do not bypass (router `matchRoute` trims slashes; paths compared case-sensitively on both sides; unmatched → deny). `pkg/rbac` `CheckRoutePermission` is deny-by-default on no match (`route_permissions.go:132-142`).
4. **Gateway JWT claims**: `ExtractJWTClaims` only reads signature-verified context claims, never parses unsigned headers (R226 fix holds, `jwt_claims.go:34-44`).

Severity tally: 0 P0, 3 P1, 3 P2.
