package middleware

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redis/go-redis/v9"

	"golang.org/x/sync/singleflight"
)

// rbac_dynamic.go implements ADR-dynamic-rbac: DB-driven route permissions
// (role_route_permissions table) with Redis cache (60s TTL), in-memory
// warm-start fallback, and hardcoded-prefix fallback when neither is available.

const (
	rbacCacheKey     = "rbac:routes:v2:all"
	rbacCacheTTL     = 60 * time.Second
	rbacMemCacheTTL  = 60 * time.Second
	rbacQueryTimeout = 3 * time.Second
)

// routePermRow is one row of the flattened role_route_permissions + roles join.
type routePermRow struct {
	RoleName string `json:"role_name"`
	RoleKey  string `json:"role_key"`
	// (R490 N1) lowercased twins, derived once at snapshot build (see
	// storeSnapshot) so the per-request CheckAccess loop does pure map
	// lookups with zero allocations on the hot path.
	roleNameLower string
	roleKeyLower  string
	Prefix        string `json:"route_prefix"`
	Level         string `json:"permission_level"`
	// TenantID is provenance only - which tenant's system role seeded the
	// row) — matching is deliberately tenant-agnostic (#80 R36) - every
	// row here is a system_role row and all per-tenant seeds grant the
	// identical 042 prefix set. Cross-tenant name-collision laundering
	// ("Administrator" minted in tenant B) is prevented at the source by
	// the reserved-name blocklist (#78), not by row filtering.
	TenantID string `json:"tenant_id"`
}

// permLevelRank orders permission levels: read < write < admin.
func permLevelRank(level string) int {
	switch strings.ToLower(level) {
	case "admin":
		return 3
	case "write":
		return 2
	case "read":
		return 1
	default:
		return 0
	}
}

// RBACResolver resolves route access decisions from role_route_permissions,
// cached in Redis and memory. It is safe for concurrent use.
type RBACResolver struct {
	rdb   *redis.Client
	dbURL string

	mu         sync.RWMutex
	pool       *pgxpool.Pool
	poolTried  bool
	snapshot   []routePermRow
	loadedAt   time.Time
	everLoaded bool
	sf         singleflight.Group
}

// NewRBACResolver creates a resolver. Either rdb or databaseURL may be empty;
// with both empty the resolver is unavailable and callers fall back to the
// hardcoded prefix list.
func NewRBACResolver(rdb *redis.Client, databaseURL string) *RBACResolver {
	return &RBACResolver{rdb: rdb, dbURL: databaseURL}
}

// --- public-path exemptions ---------------------------------------------
//
// RequireAdminScope historically ran for every request — including public
// paths — but could only block the hardcoded admin prefixes, so public
// endpoints were never affected. Dynamic rules can match arbitrary
// prefixes, so public paths must be exempted explicitly (P0 incident:
// /oauth/token was blocked by a broad DB prefix row).

var (
	exemptMu       sync.RWMutex
	exemptPrefixes []string
)

// SetRBACExemptPrefixes installs path prefixes that bypass dynamic RBAC
// handling entirely (the router's publicPaths list).
func SetRBACExemptPrefixes(prefixes []string) {
	exemptMu.Lock()
	defer exemptMu.Unlock()
	exemptPrefixes = append([]string(nil), prefixes...)
}

// isRBACExempt reports whether the path bypasses dynamic RBAC checks.
func isRBACExempt(path string) bool {
	exemptMu.RLock()
	defer exemptMu.RUnlock()
	for _, p := range exemptPrefixes {
		// (R186, R185 whitelistMatch family) non-slash entries are exact
		// matches only; slash-suffix entries are prefixes. Bare
		// strings.HasPrefix let /api/v1/oauth/token also exempt
		// /oauth/token-events/... (each colliding route today has an
		// independent in-service gate, so latent hygiene only).
		if p == path || (strings.HasSuffix(p, "/") && strings.HasPrefix(path, p)) {
			return true
		}
	}
	return false
}

// --- package-level wiring (keeps RequireAdminScope signature unchanged) ---

var (
	resolverMu sync.RWMutex
	resolver   *RBACResolver
)

// SetRBACResolver installs the process-wide resolver used by RequireAdminScope.
func SetRBACResolver(r *RBACResolver) {
	resolverMu.Lock()
	defer resolverMu.Unlock()
	resolver = r
}

// InvalidateRBACCache drops the in-memory RBAC snapshot across all gateway pods.
// Services (identity/policy) call this after role/permission changes by publishing
// to the "ggid:rbac:invalidate" Redis pub/sub channel.
func InvalidateRBACCache() {
	resolverMu.RLock()
	r := resolver
	resolverMu.RUnlock()
	if r != nil {
		r.Invalidate()
		slog.Info("RBAC cache invalidated")
	}
}

// StartRBACInvalidationListener subscribes to Redis pub/sub for cross-pod
// RBAC cache invalidation. Call once at startup; cancels when ctx is done.
func StartRBACInvalidationListener(ctx context.Context, rdb *redis.Client) {
	if rdb == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("RBAC invalidation listener panic", "error", r)
			}
		}()
		pubsub := rdb.Subscribe(ctx, "ggid:rbac:invalidate")
		defer pubsub.Close()
		ch := pubsub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-ch:
				if msg != nil {
					slog.Info("RBAC invalidation received via pub/sub", "pattern", msg.Payload)
					InvalidateRBACCache()
				}
			}
		}
	}()
}

// getRBACResolver returns the installed resolver (may be nil).
func getRBACResolver() *RBACResolver {
	resolverMu.RLock()
	defer resolverMu.RUnlock()
	return resolver
}

// WarmStart pre-loads the route-permission snapshot so the gateway can decide
// even if Redis/DB become unavailable later (in-memory fallback).
func (r *RBACResolver) WarmStart(ctx context.Context) {
	if _, err := r.load(ctx, true); err != nil {
		slog.Error("RBAC resolver warm-start", "error", err)
	}
}

// Available reports whether the resolver has ever loaded a snapshot.
// When false, RequireAdminScope falls back to the hardcoded prefix logic.
func (r *RBACResolver) Available() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.everLoaded
}

// load returns the current snapshot, refreshing from Redis/DB when stale.
// Order: fresh memory → Redis → DB (re-cache) → stale memory.
// Uses singleflight to prevent cache stampede when TTL expires.
func (r *RBACResolver) load(ctx context.Context, force bool) ([]routePermRow, error) {
	r.mu.RLock()
	fresh := r.everLoaded && time.Since(r.loadedAt) < rbacMemCacheTTL
	snap := r.snapshot
	ever := r.everLoaded
	// (R37 race fix) capture loadedAt under the same RLock: the stale-memory
	// fallback below read r.loadedAt unlocked while Invalidate()/storeSnapshot
	// write it under mu - time.Time is multi-word, torn reads are a data race.
	loadedAtSnap := r.loadedAt
	r.mu.RUnlock()

	if fresh && !force {
		return snap, nil
	}

	// Singleflight: deduplicate concurrent load requests
	rows, err, _ := r.sf.Do("rbac_load", func() (interface{}, error) {
		// Re-check freshness inside singleflight (another goroutine may have just loaded)
		r.mu.RLock()
		if r.everLoaded && time.Since(r.loadedAt) < rbacMemCacheTTL {
			rows := r.snapshot
			r.mu.RUnlock()
			return rows, nil
		}
		r.mu.RUnlock()

		// Redis cache.
		if r.rdb != nil {
			if data, err := r.rdb.Get(ctx, rbacCacheKey).Bytes(); err == nil {
				var rows []routePermRow
				if json.Unmarshal(data, &rows) == nil {
					r.storeSnapshot(rows)
					return rows, nil
				}
			}
		}

		// PostgreSQL.
		if rows, err := r.loadFromDB(ctx); err == nil {
			r.storeSnapshot(rows)
			if r.rdb != nil {
				if data, merr := json.Marshal(rows); merr == nil {
					_ = r.rdb.Set(ctx, rbacCacheKey, data, rbacCacheTTL).Err()
				}
			}
			return rows, nil
		}

		// Stale memory fallback — only if cache is not too old (max 60s staleness).
		// SECURITY: 5min window was too long — permission revocations during Redis
		// outage would take up to 5min to take effect. Reduced to 60s.
		if ever && time.Since(loadedAtSnap) < 60*time.Second {
			return snap, nil
		}
		return nil, errNoRBACData
	})
	if err != nil {
		return nil, err
	}
	return rows.([]routePermRow), nil
}

var errNoRBACData = errRBAC("rbac: no route-permission data available")

type errRBAC string

func (e errRBAC) Error() string { return string(e) }

func (r *RBACResolver) storeSnapshot(rows []routePermRow) {
	// (R490 N1) normalize role keys once here - the only funnel both the
	// DB scan and the Redis decode pass through. The slice is shared with
	// the caller, so in-place mutation covers the returned rows too.
	for i := range rows {
		rows[i].roleNameLower = strings.ToLower(rows[i].RoleName)
		rows[i].roleKeyLower = strings.ToLower(rows[i].RoleKey)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshot = rows
	r.loadedAt = time.Now()
	r.everLoaded = true
}

// Invalidate drops the in-memory snapshot (Redis expires on its own TTL).
func (r *RBACResolver) Invalidate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshot = nil
	r.everLoaded = false
	r.loadedAt = time.Time{}
}

func (r *RBACResolver) getPool(ctx context.Context) (*pgxpool.Pool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pool != nil {
		return r.pool, nil
	}
	if r.poolTried || r.dbURL == "" {
		return nil, errRBAC("rbac: database not configured")
	}
	r.poolTried = true
	pool, err := pgxpool.New(ctx, r.dbURL)
	if err != nil {
		return nil, err
	}
	r.pool = pool
	return pool, nil
}

func (r *RBACResolver) loadFromDB(ctx context.Context) ([]routePermRow, error) {
	pool, err := r.getPool(ctx)
	if err != nil {
		return nil, err
	}
	qctx, cancel := context.WithTimeout(ctx, rbacQueryTimeout)
	defer cancel()
	// SECURITY: No LIMIT 10000 — instead filter to system roles which are
	// the only globally-applicable route permissions. Tenant-scoped roles
	// are resolved per-request via the gateway RBAC middleware, not here.
	rows, err := pool.Query(qctx, `
		SELECT r.name, r.key, rrp.route_prefix, rrp.permission_level, r.tenant_id::text
		FROM role_route_permissions rrp
		JOIN roles r ON r.id = rrp.role_id
		WHERE r.system_role = true
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []routePermRow
	skipped := 0
	for rows.Next() {
		var row routePermRow
		if err := rows.Scan(&row.RoleName, &row.RoleKey, &row.Prefix, &row.Level, &row.TenantID); err != nil {
			// (#863 R64) a swallowed row is a missing permission rule: the
			// longest-prefix match below falls back to static logic and can
			// wrongly allow or 403. Surface it like any other load failure.
			return nil, fmt.Errorf("rbac: scan route permission row: %w", err)
		}
		if row.Prefix == "" || !strings.HasPrefix(row.Prefix, "/api/") {
			skipped++
		}
		out = append(out, row)
	}
	if skipped > 0 {
		slog.Warn("rbac: ignoring non-/api/ route permission rules (they cannot gate API traffic)", "count", skipped)
	}
	return out, rows.Err()
}

// CheckAccess decides whether the request may proceed based on dynamic
// route permissions. handled=false means no dynamic rule matched (or the
// resolver has no data) and the caller should fall back to static logic.
//
// Decision rules (ADR-dynamic-rbac):
//  1. Platform/tenant admin scope bypass (superuser, backwards compatible).
//  2. Longest-prefix match against role_route_permissions wins.
//  3. Required level: GET → read, all other methods → write.
//  4. Access granted if any of the user's roles (JWT roles claim, matched on
//     role name or key) holds a level >= required for the matched prefix.
func (r *RBACResolver) CheckAccess(ctx context.Context, path, method string, claims JWTCClaims) (allow, handled bool) {
	// 0. Self-service endpoints bypass dynamic RBAC — every authenticated
	// user can view/edit their own profile. Only the whitelisted exact
	// paths are exempt (see SelfServicePaths). Deep sub-resources like
	// /users/me/settings are NOT exempt and must match a dynamic rule.
	if SelfServicePaths[path] ||
		// (R186, R185 family) exact match only: bare HasPrefix also
		// classified /tenants/resolveX and /tenants/resolve/<sub> as
		// public - identity's relay gate already delimiter-bounds its
		// whitelist (whitelistMatch, 985bfbf80); the gateway classifier
		// must not over-match either.
		path == "/api/v1/tenants/resolve" {
		return false, false // not handled → static fallback
	}

	// 1. Superuser bypass — scopes claim ONLY. Role display names must never
	// grant superuser access: a tenant admin can create a role named
	// "Administrator" and would otherwise escalate to platform admin.
	// Role-based access is handled by rule 2 (role_route_permissions).
	// SECURITY (#12): platform-only paths require platform:admin SPECIFICALLY.
	// Without this gate the any-admin allow below would shadow RequireAdminScope's
	// static platformOnlyPaths enforcement, letting tenant:admin tokens reach
	// /api/v1/admin/secrets, /admin/backups (via prefix), /auth/credentials/rotation, /impersonate,
	// /auth/impersonate and /api/v1/tenants.
	if isPlatformOnlyPath(path) && !hasPlatformAdminScope(claims.Scopes) {
		return false, true // handled: denied - do not fall back to static logic
	}
	if hasAdminScope(claims.Scopes) {
		return true, true
	}

	rows, err := r.load(ctx, false)
	if err != nil {
		return false, false
	}

	// 2. Longest-prefix match.
	bestLen := -1
	required := 1 // read
	if method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
		required = 2 // write
	}
	userRoles := make(map[string]bool, len(claims.Roles)+len(claims.Scopes))
	for _, rn := range claims.Roles {
		userRoles[strings.ToLower(rn)] = true
	}

	grant := 0
	adminProtected := false // true if any role has "admin" level on the best-match prefix
	for _, row := range rows {
		// Tenant isolation: every row in the snapshot is a SYSTEM role
		// (loadFromDB filters WHERE r.system_role = true), and system
		// roles are global - they apply to all tenants. The previous
		// per-tenant equality check silently dropped these rows for every
		// tenant whose id differed from the seeding tenant (post-042
		// tenants provisioned by seedDefaultRoles get no route rows of
		// their own), leaving the dynamic subsystem inert for them
		// (#80 R36). Rows are keyed by (RoleName/RoleKey, Prefix) and all
		// per-tenant system-role seeds grant the identical 042 prefix set,
		// so global matching is the documented intent and is safe here.
		// Ignore non-API prefixes (console navigation routes like /dashboard)
		// and empty prefixes — they must never gate API traffic.
		if row.Prefix == "" || !strings.HasPrefix(row.Prefix, "/api/") {
			continue
		}
		// (#969 R62) segment-boundary anchor - same canon as #131
		// (IsAdminEndpoint) and HasPermissionForRoute below. A bare prefix
		// match would let sibling families (/api/v1/users-v2) silently
		// inherit the /api/v1/users admin rows. Prefixes may carry a
		// trailing slash (e.g. /api/v1/erp/) - the slash is already the
		// boundary, do not double it.
		anchored := row.Prefix
		if !strings.HasSuffix(anchored, "/") {
			anchored = anchored + "/"
		}
		if path != row.Prefix && !strings.HasPrefix(path, anchored) {
			continue
		}
		if len(row.Prefix) < bestLen {
			continue
		}
		if len(row.Prefix) > bestLen {
			bestLen = len(row.Prefix)
			grant = 0
			adminProtected = false // reset on new longest prefix
		}
		// Track whether this prefix is admin-protected by any role.
		if permLevelRank(row.Level) >= permLevelRank("admin") {
			adminProtected = true
		}
		// Same longest prefix: keep the highest grant among the user's roles.
		// (R490 N1) pre-normalized at snapshot build - zero alloc lookups.
		if userRoles[row.roleNameLower] || userRoles[row.roleKeyLower] {
			if lvl := permLevelRank(row.Level); lvl > grant {
				grant = lvl
			}
		}
	}

	// Permission-key fallback: if role-based grant did not suffice, check
	// whether the JWT permissions claim contains a fine-grained permission
	// (e.g. "users:read") that maps to this route's resource. This bridges
	// the gap between the permissions system (role_permissions -> JWT
	// permissions array) and the route-based RBAC system
	// (role_route_permissions).
	//
	// Security boundary: this fallback is NOT applied when the matched
	// route prefix is admin-protected (any role has "admin" level on the
	// same prefix). Without this guard, a viewer with "users:read" could
	// access GET /api/v1/users (the admin user-listing endpoint) — the
	// permission was intended for /api/v1/users/me self-service only.
	if grant < required && !adminProtected {
		if HasPermissionForRoute(path, method, claims.Permissions) {
			grant = required
		}
	}

	if bestLen < 0 {
		// No dynamic rule for this path — caller applies static logic.
		return false, false
	}
	return grant >= required, true
}

// routePermissionResource maps API route prefixes to the permission resource
// type used in the permissions table (e.g. "/api/v1/users" -> "users").
// Longest-prefix match wins. This bridges fine-grained JWT permissions
// ("users:read") to route-level access decisions.
var routePermissionResource = map[string]string{
	"/api/v1/users":              "users",
	"/api/v1/roles":              "roles",
	"/api/v1/audit":              "audit", // bare alias mount (audit http.go handleEvents) - pentest 2026-12-02 S2-1-A
	"/api/v1/audit/":             "audit",
	"/api/v1/policies":           "policies",
	"/api/v1/webhooks":           "webhooks",
	"/api/v1/oauth/clients":      "oauth_clients",
	"/api/v1/settings/":          "settings",
	"/api/v1/identity/dashboard": "dashboard",
	"/api/v1/inventory":          "inventory",
	"/api/v1/security":           "security",
	"/api/v1/orders":             "orders",
}

// routeSpecialVerbs maps known special-suffix routes to the purpose-minted
// verb the seed canon uses for them (#446 R234). Keyed by path suffix.
var routeSpecialVerbs = map[string]string{
	"/freeze":         "freeze",
	"/unfreeze":       "freeze", // same permission family governs both arms
	"/reset-password": "reset_password",
	"/assign-role":    "assign_role",
	"/import":         "import",
	"/export":         "export",
}

// HasPermissionForRoute checks whether the JWT permissions array contains a
// key (e.g. "users:read") that grants access to the route's resource for the
// given HTTP method. GET/HEAD/OPTIONS require "resource:read"; all other
// methods require a mutating action on the resource. (#444 R233) the seed
// canon (pkg/rbac SystemPermissions) mints create/update/delete verbs, not a
// literal "write", so any mutating verb now satisfies the write requirement
// (a users:update:tenant key authorizes PUT /api/v1/users/{id}). A
// "resource:admin" key grants all actions.
func HasPermissionForRoute(path, method string, perms []string) bool {
	if len(perms) == 0 {
		return false
	}
	// Longest-prefix match to find the resource type.
	resource := ""
	bestLen := 0
	for prefix, res := range routePermissionResource {
		// SECURITY: Match must be at a path segment boundary to prevent
		// /api/v1/users-external matching /api/v1/users.
		if (path == prefix || strings.HasPrefix(path, prefix+"/")) && len(prefix) > bestLen {
			resource = res
			bestLen = len(prefix)
		}
	}
	if resource == "" {
		return false
	}
	action := "write"
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		action = "read"
	}
	// (#444 R233) write is satisfied by ANY mutating verb the seed canon can
	// mint; read stays literal.
	variants := []string{resource + ":" + action}
	if action == "write" {
		variants = append(variants,
			resource+":create", resource+":update",
			resource+":delete", resource+":patch")
	}
	// (#446 R234) purpose-minted special verbs: the seed canon mints
	// users:freeze / users:reset_password / users:assign_role / users:import
	// / users:export etc. These must authorize THEIR OWN routes without
	// leaking into the generic write family (adding export to the family
	// would grant DELETE - escalation). The matcher knows the path, so a
	// special-suffix route additionally accepts its own verb: the
	// purpose-built permission and the generic update grant both pass,
	// everything else does not.
	for suffix, verb := range routeSpecialVerbs {
		if strings.HasSuffix(path, suffix) {
			variants = append(variants, resource+":"+verb)
		}
	}
	adminKey := resource + ":admin"
	for _, p := range perms {
		pl := strings.ToLower(p)
		// Match exact (users:read) or prefix (users:read:tenant, users:read:instance).
		// Permissions use 3-segment format "resource:action:scope" but route checks
		// only know resource:action, so prefix match covers all scope variants.
		if pl == adminKey {
			return true
		}
		for _, required := range variants {
			if pl == required || strings.HasPrefix(pl, required+":") {
				return true
			}
		}
	}
	return false
}
