# IAM Review 2026-08-30 — Architecture Consistency of Fix Commits (ddd8d8f96..11391fb2a)

Scope: did the 7 review-fix commits (ddd8d8f96, ccd411a17, 8c88ff751, 6ef780b02, 9f69067b8, 11391fb2a) introduce NEW inconsistencies? Standing backlog (Gateway direct pgx, gRPC 0 consumers, OpenAPI shells, 4 error formats, DBConfig dup, conf vs config, cursor-vs-offset, writeServiceError standalone, PasswordPolicy mixed tags, json.Encode 336, Swagger 2.0, no framework/header versioning) excluded.

## Findings: 4 P1 (new), 2 P2 (new)

### P1-1. Two `platformOnlyPaths` lists with different contents; #12 made both simultaneously live
- `services/gateway/internal/middleware/rbac.go:221-230` (blame b50f36aca2, 08-03): `"/api/v1/admin/", "/api/v1/admin/secrets", "/api/v1/admin/backup", "/api/v1/admin/key-rotation", "/api/v1/impersonate", "/api/v1/auth/impersonate", "/api/v1/system/", "/api/v1/tenants"`
- `services/gateway/internal/router/router.go:852-857` (blame 206f3835c7 07-19 + 35668a7f7a 07-21): `"/api/v1/system/", "/api/v1/tenants/create", "/api/v1/org/tenants/suspend", "/api/v1/org/tenants/activate", "/api/v1/admin/audit/global", "/api/v1/admin/threats/dashboard"`
- Same var name, two packages, zero shared source. Contents disagree in BOTH directions:
  - Only in middleware list: `/api/v1/admin/secrets|backup|key-rotation`, `/api/v1/impersonate`, `/api/v1/auth/impersonate`, broad `/api/v1/tenants` (all tenant GETs), broad `/api/v1/admin/`.
  - Only in router list: `/api/v1/tenants/create`, `/api/v1/org/tenants/suspend|activate`, `/api/v1/admin/audit/global`, `/api/v1/admin/threats/dashboard`.
- Why NEW: before 9f69067b8 (#12 gate at `rbac_dynamic.go:355-360`), the dynamic resolver path let any-admin through, so the middleware list was only enforced in the static fallback; router's `checkRouteScope` was effectively the sole live platform-only gate on resolver-available traffic. #12 activated the middleware list on the hot path. Both lists are now live at once.
- Precedence (traced): neither wins — `Gateway.ServeHTTP` runs `checkRouteScope` FIRST (`router.go:324`) before the auth chain; `RequireAdminScope` then applies dynamic-check-else-static WITHIN middleware. Effective requirement = AND of both layers (union of restrictions). Today no hole, but every path that exists in only one list has single-layer enforcement: add a new platform endpoint to one list only and it silently loses its backstop. `/api/v1/org/tenants/*` and `/api/v1/admin/audit/global` already rely solely on the router list — the #12 gate passes tenant:admin there; conversely `/api/v1/impersonate` relies solely on middleware (#9 removed `/api/v1/tenants` from router AdminOnlyPaths, router never listed impersonate).
- Fix direction: extract one shared `PlatformOnlyPaths()` (exported from middleware) consumed by both `rbac.go`/`rbac_dynamic.go` and `router.checkRouteScope`, with a test asserting router list ⊆ shared list.

### P1-2. #12 hardened the JWT path only: API-key tenant:admin still passes platform-only paths
- `rbac.go` static path: the API-key-scope branch (lines ~146-173, `APIKeyScopesKey`) returns success for tenant:admin API keys BEFORE the `platformOnlyPaths` loop (line 236). API-key requests carry no JWT subject, so they never reach the #12 dynamic gate (`rbac_dynamic.go:360` keys off JWT `claims.Scopes`).
- Result after #12: on `/api/v1/admin/secrets` etc., JWT tenant:admin → 403 (dynamic gate), API-key tenant:admin → allowed (static branch). Credential-type-dependent enforcement introduced by an incomplete fix; #12's regression test covered the JWT case only.
- Fix direction: in the static API-key branch, apply the same `isPlatformOnlyPath(path) && !hasPlatformAdminScope(apiKeyScopes)` check before returning success.

### P1-3. Documented k8s install path defeats the #13 ConfigMap fix (zero-migration crash resurrected)
- New flow (#13): migrations ship via `kubectl apply -k deploy/` (`deploy/kustomization.yaml` configMapGenerator → `ggid-migrations`).
- `docs/integration-manual.md:631-636` still documents `kubectl apply -f deploy/k8s/`. `-f dir` does not process `deploy/kustomization.yaml` (it lives at deploy/ root, outside the dir) → Job applied without the generated ConfigMap → empty mount → zero migrations applied → the exact crash-loop #13 fixed, via the officially documented path.
- `deploy/k8s/README.md` has no migrate instructions (no stale ref, but also no pointer to `apply -k deploy/`).
- Fix: update integration-manual section C to `kubectl apply -k deploy/` and add a line to deploy/k8s/README.md.

### P1-4. #11 body-cap layering: three caps, three client-visible error shapes, config knob dead above 10MB
- Chain after #11 (9f69067b8): `RouteBodySizeMiddleware` (router.go:773) → `middleware.MaxBodySize(gw.maxBodySize())` (router.go:772; bodysize.go:13-15 writes a BARE 413 with no body on Content-Length precheck) → NEW hardcoded `http.MaxBytesReader(w, r.Body, 10<<20)` inside the inner handler (router.go:749).
- Repo-wide grep for `MaxBytesError`: 0 handlers. When the inner 10MB cap trips mid-read, decode fails with "http: request body too large" and handlers emit generic 400 JSON (e.g. `{"error":"invalid JSON"}` router.go:1678-1679). Client sees three inconsistent outcomes for the same condition depending on which layer trips: body-less 413 (outer), 400-JSON "invalid JSON" (inner cap), route-level shape.
- Config shadowing: `gw.maxBodySize()` (router.go:957, env-tunable) is the OUTER cap; the inner cap is hardcoded 10MB. Setting the gateway max-body env to e.g. 50MB is silently clamped to 10MB — operator knob dead above the default. `injectTenantIntoBody` (router.go:1010-1021) even documents the inner cap as authoritative.
- Fix direction: delete the hardcoded inner MaxBytesReader (outer configurable one already wraps every request) or derive it from `gw.maxBodySize()`; add a `*http.MaxBytesError` → 413 JSON branch in the shared error path.

### P2-1. #13 escaping pass fixed only dev compose; prod guard uses unescaped `$(psql ...)` (drift among the three copies)
- dev `deploy/docker-compose.yaml:118`: `TABLES=$$(psql "$$DATABASE_URL" ...` (fully escaped).
- prod `deploy/docker-compose.prod.yaml:147`: `TABLES=$(psql "$$DATABASE_URL" ...` — command substitution UNescaped while the var in the same line IS escaped. Commit message itself says "dev compose script dollars now escaped (88643)" — prod was missed. Current compose v2 leaves `$(...)` literal (with a warning); a stricter interpolation mode silently breaks the prod initialized-DB guard.
- k8s `deploy/k8s/db-migrate-job.yaml:29`: plain `$(ls ...)` — correct there (no compose interpolation).
- Sort algorithm itself is identical in all three copies (numeric `ls|sed|sort -n|sed`, quoted in situ) — CLEAN on ordering.

### P2-2. Three copies of migration logic now explicitly diverge on idempotency guard
- dev (118-130) and prod (147-159) compose: skip-if-initialized guard. k8s job (25-33): NO guard — always re-applies ALL migrations with `ON_ERROR_STOP=1`. Mitigated by mostly-idempotent SQL (01_all_up.sql: 37 CREATE TABLE vs 98 IF NOT EXISTS; 013 uses ADD COLUMN IF NOT EXISTS), so re-runs usually survive; any future non-idempotent migration file breaks only the k8s path. Guard asymmetry predates #13 (diff touched only the loop line), but #13 cemented the 3-copy duplication without extracting a shared script (e.g. `deploy/migrations/apply.sh` mounted by all three).

## CLEAN items
- Item 3 (dangling tenant-create refs): CLEAN. Identity `tenant_handlers.go` returns no `api_key` on create (only mention is a DELETE cleanup list, :530); console `console/src/api/client.ts` createTenant returns plain Tenant and `TenantForm.tsx` only refetches — nothing parses `api_key`; `docs/multi-tenancy-guide.md:316` / `docs/architecture/overview.md:107` reference `POST /api/v1/tenants` which still exists via identity proxy. No dangling comments referencing handleTenantCreate/List found in gateway.
- Item 4a (oauth 503 shape): CLEAN. `services/oauth/.../server.go:1694` 503 uses `writeJSON` with `{"error":{code,message,detail}}` — identical envelope to the neighboring 400s (:1702-1710).
- Item 5 (AUDIT_HASH_CHAIN_SECRET): CLEAN for helm — `deploy/helm/ggid/templates/deployments.yaml:90-94` sets it via secretKeyRef. Raw `deploy/k8s/` contains no audit Deployment at all (only `audit:read` scope strings in mcp/erp demos), so no k8s audit crash-loop exists. Note for future: if audit is added to raw k8s, the env must come along.

## Verdict
The fix commits resolved their targeted findings but introduced 4 new P1 inconsistencies: dual platform-only path lists activated simultaneously (#12), JWT-vs-API-key enforcement split (#12), documented k8s install path bypassing the generated ConfigMap (#13/#15 docs), and triple body-cap with unshaped 413s plus a shadowed config knob (#11).
