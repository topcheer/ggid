package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"time"
)

// seedSnapshot populates Redis with a canned route-permission snapshot.
func seedSnapshot(t *testing.T, rdb *redis.Client, rows []routePermRow) {
	t.Helper()
	data, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := rdb.Set(context.Background(), rbacCacheKey, data, 0).Err(); err != nil {
		t.Fatalf("seed redis: %v", err)
	}
}

func TestRBACResolver_UnavailableWithoutData(t *testing.T) {
	r := NewRBACResolver(nil, "") // no redis, no db
	if r.Available() {
		t.Error("resolver should be unavailable with no data source")
	}
	_, handled := r.CheckAccess(context.Background(), "/api/v1/users", http.MethodGet, JWTCClaims{})
	if handled {
		t.Error("unavailable resolver must not handle decisions")
	}
}

// (#16) regression: the shared platform-only list must include the paths
// merged from the router's deleted copy, and tenant:admin API keys must be
// denied on platform-only paths (the API-key branch previously returned
// before the platform-only check).
func TestRequireAdminScope_APIKeyPlatformOnlyPaths(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	mkAPIKeyReq := func(path string, scopes ...string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		ctx := context.WithValue(req.Context(), APIKeyScopesKey, []string(scopes))
		return req.WithContext(ctx)
	}

	// tenant:admin API key on a platform-only path -> 403 (was allowed pre-#16).
	rec := httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, mkAPIKeyReq("/api/v1/admin/secrets", "tenant:admin"))
	if rec.Code != http.StatusForbidden {
		t.Errorf("tenant:admin API key on /api/v1/admin/secrets: %d, want 403", rec.Code)
	}
	// NOTE: /api/v1/org/tenants/* is NOT an IsAdminEndpoint path, so this
	// middleware lets it through; its platform-only enforcement lives in the
	// router's checkRouteScope (JWT) / JWTAuth route permissions (API keys).
	// The merged-list coverage for org paths is asserted separately in
	// TestIsPlatformOnlyPath_MergedList.
	// platform:admin API key on a platform-only path -> allowed.
	rec = httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, mkAPIKeyReq("/api/v1/admin/secrets", "platform:admin"))
	if rec.Code != http.StatusOK {
		t.Errorf("platform:admin API key on /api/v1/admin/secrets: %d, want 200", rec.Code)
	}
	// tenant:admin API key on an admin-but-not-platform path -> still allowed.
	rec = httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, mkAPIKeyReq("/api/v1/roles", "tenant:admin"))
	if rec.Code != http.StatusOK {
		t.Errorf("tenant:admin API key on /api/v1/roles: %d, want 200", rec.Code)
	}
}

// (#20) regression: JWTAuth's API-key wildcard fallback must not let
// tenant:admin through platform-only paths that lack a resource mapping
// (org/tenants/* etc.); platform:admin / * still pass.
func TestJWTAuth_APIKeyWildcardPlatformOnlyPaths(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := JWTAuth(nil, false, "", "")(okHandler)

	mk := func(path string, scopes ...string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("X-API-Key", "ggid_test_key")
		ctx := context.WithValue(req.Context(), APIKeyScopesKey, []string(scopes))
		return req.WithContext(ctx)
	}

	// tenant:admin wildcard on unmapped platform-only path -> 403 (was allowed pre-#20).
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, mk("/api/v1/org/tenants/suspend", "tenant:admin"))
	if rec.Code != http.StatusForbidden {
		t.Errorf("tenant:admin API key on /api/v1/org/tenants/suspend: %d, want 403", rec.Code)
	}
	// platform:admin on the same path -> allowed by the gateway gate.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, mk("/api/v1/org/tenants/suspend", "platform:admin"))
	if rec.Code != http.StatusOK {
		t.Errorf("platform:admin API key on /api/v1/org/tenants/suspend: %d, want 200", rec.Code)
	}
	// tenant:admin on an unmapped NON-platform path -> wildcard still works.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, mk("/api/v1/some/unmapped/route", "tenant:admin"))
	if rec.Code != http.StatusOK {
		t.Errorf("tenant:admin API key on unmapped non-platform route: %d, want 200", rec.Code)
	}
}

// (#16) single source of truth: the middleware list covers both the old
// middleware-only paths and the router-only paths merged in.
func TestIsPlatformOnlyPath_MergedList(t *testing.T) {
	for _, p := range []string{
		"/api/v1/admin/secrets",
		"/api/v1/auth/credentials/rotation", // (#35) real route (old pair was dead)
		"/api/v1/impersonate",
		"/api/v1/auth/impersonate",
		"/api/v1/tenants",
		"/api/v1/system/anything",
		"/api/v1/org/tenants/suspend",
		"/api/v1/org/tenants/activate",
	} {
		if !isPlatformOnlyPath(p) {
			t.Errorf("isPlatformOnlyPath(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"/api/v1/users", "/api/v1/roles", "/api/v1/org/tenants/list"} {
		if isPlatformOnlyPath(p) {
			t.Errorf("isPlatformOnlyPath(%q) = true, want false", p)
		}
	}
}

// (#12) regression: the dynamic any-admin superuser bypass must NOT shadow
// the static platformOnlyPaths gate - a tenant:admin token reaching
// /api/v1/admin/secrets (or /impersonate, /api/v1/tenants) must be denied
// even though hasAdminScope(tenant:admin) is true.
func TestRBACResolver_PlatformOnlyPathsRequirePlatformAdmin(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Administrator", RoleKey: "admin", Prefix: "/api/v1/", Level: "admin"},
	})

	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())
	if !r.Available() {
		t.Fatal("resolver should be available after warm start")
	}
	ctx := context.Background()

	platformOnly := []string{
		"/api/v1/admin/secrets",
		"/api/v1/auth/credentials/rotation", // (#35) real route (old pair was dead)
		"/api/v1/impersonate",
		"/api/v1/auth/impersonate",
		"/api/v1/tenants",
		"/api/v1/system/settings",      // (#21) was missing from this slice
		"/api/v1/org/tenants/suspend",  // (#16-merged, was untested here)
		"/api/v1/org/tenants/activate", // (#16-merged, was untested here)
	}
	for _, path := range platformOnly {
		allow, handled := r.CheckAccess(ctx, path, http.MethodGet, JWTCClaims{Scopes: []string{"tenant:admin"}})
		if !handled || allow {
			t.Errorf("tenant:admin on %s: allow=%v handled=%v - must be handled+denied", path, allow, handled)
		}
	}
	// platform:admin still passes the platform-only gate.
	allow, handled := r.CheckAccess(ctx, "/api/v1/admin/secrets", http.MethodGet, JWTCClaims{Scopes: []string{"platform:admin"}})
	if !handled || !allow {
		t.Errorf("platform:admin on /api/v1/admin/secrets: allow=%v handled=%v - must be allowed", allow, handled)
	}
	// Non-platform paths keep the any-admin bypass (backwards compatible).
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodPost, JWTCClaims{Scopes: []string{"tenant:admin"}})
	if !handled || !allow {
		t.Errorf("tenant:admin on /api/v1/users: allow=%v handled=%v - must stay allowed", allow, handled)
	}
}

func TestRBACResolver_RoleGrantAndDeny(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Administrator", RoleKey: "admin", Prefix: "/api/v1/users", Level: "admin"},
		{RoleName: "Viewer", RoleKey: "viewer", Prefix: "/api/v1/users", Level: "read"},
	})

	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())
	if !r.Available() {
		t.Fatal("resolver should be available after warm start")
	}
	ctx := context.Background()

	// Viewer can GET (read).
	allow, handled := r.CheckAccess(ctx, "/api/v1/users", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled || !allow {
		t.Errorf("viewer GET: allow=%v handled=%v", allow, handled)
	}
	// Viewer cannot POST (requires write).
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodPost, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled || allow {
		t.Errorf("viewer POST: allow=%v handled=%v", allow, handled)
	}
	// Administrator (role name) can POST.
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodPost, JWTCClaims{Roles: []string{"Administrator"}})
	if !handled || !allow {
		t.Errorf("admin POST: allow=%v handled=%v", allow, handled)
	}
	// Role key match also works.
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodDelete, JWTCClaims{Roles: []string{"admin"}})
	if !handled || !allow {
		t.Errorf("admin key DELETE: allow=%v handled=%v", allow, handled)
	}
	// Unknown role denied.
	allow, handled = r.CheckAccess(ctx, "/api/v1/users", http.MethodGet, JWTCClaims{Roles: []string{"Stranger"}})
	if !handled || allow {
		t.Errorf("stranger GET: allow=%v handled=%v", allow, handled)
	}
	// Unmatched path → not handled (static fallback).
	_, handled = r.CheckAccess(ctx, "/api/v1/unknown", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if handled {
		t.Error("unmatched path should not be handled dynamically")
	}
}

func TestRBACResolver_AdminBypass(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	seedSnapshot(t, rdb, []routePermRow{})

	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())

	// platform:admin scope bypasses all dynamic rules.
	allow, handled := r.CheckAccess(context.Background(), "/api/v1/anything", http.MethodDelete,
		JWTCClaims{Scopes: []string{"platform:admin"}})
	if !allow || !handled {
		t.Errorf("admin bypass: allow=%v handled=%v", allow, handled)
	}
	// tenant:admin scope also bypasses.
	allow, handled = r.CheckAccess(context.Background(), "/api/v1/anything", http.MethodDelete,
		JWTCClaims{Scopes: []string{"tenant:admin"}})
	if !allow || !handled {
		t.Errorf("tenant admin bypass: allow=%v handled=%v", allow, handled)
	}
}

// TestRBACResolver_RoleNameNoBypass guards the privilege-escalation fix:
// role display names in the roles claim must NEVER trigger the superuser
// bypass — a tenant admin can create a role named "Administrator" and would
// otherwise escalate. Admin access must come from admin scopes or explicit
// role_route_permissions rules.
func TestRBACResolver_RoleNameNoBypass(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	seedSnapshot(t, rdb, []routePermRow{})

	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())

	for _, roleName := range []string{"Administrator", "Tenant Administrator", "Platform Administrator", "SuperAdmin"} {
		allow, handled := r.CheckAccess(context.Background(), "/api/v1/anything", http.MethodDelete,
			JWTCClaims{Roles: []string{roleName}})
		if allow {
			t.Errorf("role name %q must not grant superuser bypass (allow=true)", roleName)
		}
		_ = handled
	}

	// Loose scope strings forgeable via tenant-controlled role keys must not
	// grant bypass either — only namespaced platform:admin/tenant:admin.
	for _, scope := range []string{"admin", "administrator", "superadmin", "*", "roles:write"} {
		allow, _ := r.CheckAccess(context.Background(), "/api/v1/anything", http.MethodDelete,
			JWTCClaims{Scopes: []string{scope}})
		if allow {
			t.Errorf("forgeable scope %q must not grant superuser bypass", scope)
		}
	}
}

func TestRBACResolver_LongestPrefixWins(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Viewer", RoleKey: "viewer", Prefix: "/api/v1/users", Level: "read"},
		{RoleName: "Manager", RoleKey: "manager", Prefix: "/api/v1/users/me", Level: "write"},
	})
	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())
	ctx := context.Background()

	// Longer prefix (/users/me) governs: manager has write there.
	allow, handled := r.CheckAccess(ctx, "/api/v1/users/me/settings", http.MethodPost, JWTCClaims{Roles: []string{"Manager"}})
	if !handled || !allow {
		t.Errorf("manager POST /users/me: allow=%v handled=%v", allow, handled)
	}
	// Viewer only matched on the shorter prefix → no grant at longer prefix.
	allow, handled = r.CheckAccess(ctx, "/api/v1/users/me/settings", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled || allow {
		t.Errorf("viewer under longer prefix: allow=%v handled=%v", allow, handled)
	}
}

func TestRBACResolver_StaleMemoryFallback(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Viewer", RoleKey: "viewer", Prefix: "/api/v1/users", Level: "read"},
	})
	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())

	// Kill Redis — resolver must keep serving the stale in-memory snapshot.
	mr.Close()
	allow, handled := r.CheckAccess(context.Background(), "/api/v1/users", http.MethodGet, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled || !allow {
		t.Errorf("stale fallback: allow=%v handled=%v", allow, handled)
	}
}

func TestRequireAdminScope_DynamicAndFallback(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Viewer", RoleKey: "viewer", Prefix: "/api/v1/users", Level: "read"},
	})
	res := NewRBACResolver(rdb, "")
	res.WarmStart(context.Background())
	SetRBACResolver(res)
	defer SetRBACResolver(nil)

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	_ = okHandler // used below

	// R226 P0: Use context claims instead of unsigned JWT.
	mkCtx := func(roles ...string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
		// Set verified claims in context (simulates JWTAuth).
		claims := JWTCClaims{Subject: "u1", Roles: roles, Scopes: []string{"viewer"}}
		ctx := context.WithValue(req.Context(), claimsKey, claims)
		return req.WithContext(ctx)
	}

	// Dynamic allow: viewer GET.
	req := mkCtx("Viewer")
	req.Method = http.MethodGet
	rec := httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("viewer GET: %d, want 200", rec.Code)
	}

	// Dynamic deny: viewer POST.
	req = mkCtx("Viewer")
	req.Method = http.MethodPost
	rec = httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("viewer POST: %d, want 403", rec.Code)
	}

	// Fallback path: resolver has no rule for /api/v1/audit/ → static admin
	req = mkCtx("Viewer")
	req.URL.Path = "/api/v1/audit/events"
	rec = httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("static fallback audit: %d, want 403", rec.Code)
	}

	// Fallback path: non-admin path passes.
	// (#796 R36) sample path updated: /api/v1/flows became an admin route
	// (joiner-flow alias escape fix) - a plain profile path is the new
	// non-admin sample.
	req = mkCtx("Viewer")
	req.URL.Path = "/api/v1/users"
	rec = httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("non-admin path: %d, want 200", rec.Code)
	}
}

// TestRBACResolver_P0Incident reproduces the production incident where a
// broad/console route prefix in role_route_permissions blocked public and
// unrelated API traffic.
func TestRBACResolver_P0Incident(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	// Console navigation routes + a catch-all prefix, as seeded via the
	// policy service permissions API.
	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Viewer", RoleKey: "viewer", Prefix: "/dashboard", Level: "read"},
		{RoleName: "Viewer", RoleKey: "viewer", Prefix: "/", Level: "read"},
		{RoleName: "Administrator", RoleKey: "admin", Prefix: "/api/v1/users", Level: "admin"},
	})
	r := NewRBACResolver(rdb, "")
	r.WarmStart(context.Background())
	ctx := context.Background()

	// Non-API prefixes must be ignored entirely → not handled dynamically.
	if _, handled := r.CheckAccess(ctx, "/oauth/token", http.MethodPost, JWTCClaims{}); handled {
		t.Error("/oauth/token must not be handled by console/catch-all prefixes")
	}
	if _, handled := r.CheckAccess(ctx, "/api/v1/oauth/token", http.MethodPost, JWTCClaims{}); handled {
		t.Error("/api/v1/oauth/token must not be gated by '/' prefix")
	}

	// Real API rule still enforced.
	allow, handled := r.CheckAccess(ctx, "/api/v1/users", http.MethodPost, JWTCClaims{Roles: []string{"Viewer"}})
	if !handled || allow {
		t.Errorf("viewer POST /api/v1/users: allow=%v handled=%v", allow, handled)
	}
}

// TestRequireAdminScope_PublicExempt verifies public paths bypass RBAC even
// when a dynamic rule would otherwise match.
func TestRequireAdminScope_PublicExempt(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	seedSnapshot(t, rdb, []routePermRow{
		{RoleName: "Administrator", RoleKey: "admin", Prefix: "/api/v1/system/", Level: "admin"},
	})
	res := NewRBACResolver(rdb, "")
	res.WarmStart(context.Background())
	SetRBACResolver(res)
	SetRBACExemptPrefixes([]string{"/api/v1/system/status", "/api/v1/oauth/token", "/oauth/"})
	defer func() {
		SetRBACResolver(nil)
		SetRBACExemptPrefixes(nil)
	}()

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Public path overlapping an admin prefix → pass without any JWT.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/status", nil)
	rec := httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("public /api/v1/system/status: %d, want 200", rec.Code)
	}

	// Public token endpoint → pass.
	req = httptest.NewRequest(http.MethodPost, "/oauth/token", nil)
	rec = httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("public /oauth/token: %d, want 200", rec.Code)
	}

	// Non-public admin path without JWT still falls through to JWTAuth
	// (pass-through here, 401 happens upstream).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/system/config", nil)
	rec = httptest.NewRecorder()
	RequireAdminScope(okHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("no-JWT admin path should defer to JWTAuth: %d, want 200", rec.Code)
	}
}

func b64url(b []byte) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	out := make([]byte, 0, len(b)*2)
	for i := 0; i < len(b); i += 3 {
		var n uint32
		remain := len(b) - i
		n = uint32(b[i]) << 16
		if remain > 1 {
			n |= uint32(b[i+1]) << 8
		}
		if remain > 2 {
			n |= uint32(b[i+2])
		}
		out = append(out, enc[(n>>18)&63], enc[(n>>12)&63])
		if remain > 1 {
			out = append(out, enc[(n>>6)&63])
		}
		if remain > 2 {
			out = append(out, enc[n&63])
		}
	}
	return string(out)
}

// (R37 race regression) load() must not read r.loadedAt outside the mutex:
// the stale-memory fallback used to read it unlocked while Invalidate()/
// storeSnapshot write under mu. time.Time is multi-word - a torn read is a
// data race. Run with -race; the goroutine interleaving below hits the
// fallback path (no redis, no db -> loadFromDB fails) concurrent with
// invalidation.
func TestRBACResolver_LoadVsInvalidate_Race_R37(t *testing.T) {
	r := NewRBACResolver(nil, "") // no redis, no db -> load() reaches stale fallback
	// seed a snapshot so the fallback has something to consider
	r.mu.Lock()
	r.snapshot = []routePermRow{{RoleName: "viewer", Prefix: "/x"}}
	r.everLoaded = true
	r.loadedAt = time.Now().Add(-30 * time.Second) // inside 60s staleness window
	r.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			_, _ = r.load(context.Background(), false)
		}
	}()
	for i := 0; i < 200; i++ {
		r.Invalidate()
	}
	<-done
}
