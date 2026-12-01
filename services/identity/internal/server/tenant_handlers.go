package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/rbac"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TenantInfo represents a minimal tenant record for resolution.
type TenantInfo struct {
	ID   string `json:"tenant_id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// BootstrapRequest is the request body for POST /api/v1/system/bootstrap.
type BootstrapRequest struct {
	TenantName        string   `json:"tenant_name"`
	TenantSlug        string   `json:"tenant_slug"`
	AdminUsername     string   `json:"admin_username"`
	AdminEmail        string   `json:"admin_email"`
	AdminPassword     string   `json:"admin_password"`
	WebAuthnRPID      string   `json:"webauthn_rp_id"`
	WebAuthnRPOrigins []string `json:"webauthn_rp_origins"`
}

// BootstrapResponse is returned on successful bootstrap.
type BootstrapResponse struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	Success  bool   `json:"success"`
}

// handleTenantResolve resolves a tenant by slug to its ID.
// GET /api/v1/tenants/resolve?slug=xxx
// hasPlatformAdminScope checks if the X-Scopes header contains the exact
// "platform:admin" scope. SECURITY (R285): strings.Contains was vulnerable to
// substring bypass (e.g. "xplatform:admin"). (#439 R228) strings.Fields split
// on WHITESPACE while every sibling parser splits X-Scopes on commas, so a
// comma-formatted multi-scope platform admin ("platform:admin,tenant:admin")
// was silently 403'd - delegate to the package's canonical comma-split
// exact-token helper.
// tenantSlugPattern validates tenant slugs (bootstrap + create paths).
// (#470 R263) hoisted from per-request MustCompile.
var tenantSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,48}$`)

func hasPlatformAdminScope(r *http.Request) bool {
	return platformAdminScope(r.Header.Get("X-Scopes"))
}

func (h *HTTPHandler) handleTenantResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	slug := r.URL.Query().Get("slug")
	if slug == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "slug parameter is required"})
		return
	}

	row := h.svc.Pool().QueryRow(r.Context(),
		`SELECT id::text, name, slug FROM tenants WHERE slug = $1 AND status = 'active'`, slug)

	var t TenantInfo
	if err := row.Scan(&t.ID, &t.Name, &t.Slug); err != nil {
		// (#465 R259) any scan error (incl. DB outage) used to surface as
		// 404 - misclassifying outages as client misses.
		if errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("tenant resolve: not found", "slug", slug)
			writeJSONError(w, http.StatusNotFound, "tenant not found")
			return
		}
		slog.Error("tenant resolve: scan error", "slug", slug, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to resolve tenant")
		return
	}

	writeJSON(w, http.StatusOK, t)
}

var (
	sysInitCacheMu                       sync.Mutex
	sysInitCacheAt                       time.Time
	sysInitTenantCount, sysInitUserCount int
)

// handleSystemInitialized checks whether the system has been initialized.
// GET /api/v1/system/initialized
func (h *HTTPHandler) handleSystemInitialized(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	ctx := r.Context()
	// (#313 R129 hygiene) this endpoint is unauthenticated and fetched on
	// every login-page load; the two COUNT(*) scans ran per request. The
	// boolean flips false->true exactly once in the system's lifetime, so a
	// short TTL cache is trivially safe (30s staleness on count fields).
	sysInitCacheMu.Lock()
	cacheFresh := time.Since(sysInitCacheAt) < 30*time.Second
	sysInitCacheMu.Unlock()
	if !cacheFresh {
		var tenantCount, userCount int
		// (#479(C) R270) two serial counts merged into one round-trip on
		// the bootstrap/system-check path.
		if err := h.svc.Pool().QueryRow(ctx, `
			SELECT (SELECT count(*) FROM tenants),
			       (SELECT count(*) FROM users WHERE deleted_at IS NULL)
		`).Scan(&tenantCount, &userCount); err != nil {
			tenantCount = 0
			userCount = 0
		}
		sysInitCacheMu.Lock()
		sysInitTenantCount, sysInitUserCount = tenantCount, userCount
		sysInitCacheAt = time.Now()
		sysInitCacheMu.Unlock()
	}
	sysInitCacheMu.Lock()
	tenantCount, userCount := sysInitTenantCount, sysInitUserCount
	sysInitCacheMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"initialized":  tenantCount > 0 && userCount > 0,
		"tenant_count": tenantCount,
		"user_count":   userCount,
	})
}

// handleSystemBootstrap performs first-time system initialization.
// POST /api/v1/system/bootstrap
// Security: only works when user_count == 0 (self-disabling after first use).
func (h *HTTPHandler) handleSystemBootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	// Parse request body.
	var req BootstrapRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	// Validate required fields.
	if req.TenantName == "" || req.TenantSlug == "" || req.AdminUsername == "" ||
		req.AdminEmail == "" || req.AdminPassword == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "all fields are required"})
		return
	}

	// (#461 R255 sa-158) format gates mirroring the tenantCreate arm
	// (:579) - bootstrap previously validated required-ness only, so a
	// slug with invalid charset or oversized name/email reached the
	// INSERT (500 on VARCHAR overflow, invalid slug locked in as the
	// ON CONFLICT uniqueness key).
	if len(req.TenantName) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tenant name too long (max 100)"})
		return
	}
	if !tenantSlugPattern.MatchString(req.TenantSlug) { // (#470 R263) hoisted
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "slug must match ^[a-z0-9][a-z0-9-]{0,48}$"})
		return
	}
	if len(req.AdminUsername) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "admin username too long (max 64)"})
		return
	}
	if !strings.Contains(req.AdminEmail, "@") || len(req.AdminEmail) > 320 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "admin email must be a valid address (max 320)"})
		return
	}

	// Validate password strength (basic policy).
	if len(req.AdminPassword) < 8 || len(req.AdminPassword) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters"})
		return
	}

	ctx := r.Context()

	// Security check: refuse if system already initialized.
	var userCount int
	if err := h.svc.Pool().QueryRow(ctx, `SELECT count(*) FROM users WHERE deleted_at IS NULL`).Scan(&userCount); err != nil {
		slog.Error("bootstrap: failed to count users", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to check system state"})
		return
	}
	if userCount > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "system already initialized"})
		return
	}

	// 1. Create tenant (or use existing if already present).
	var tenantIDStr string
	err := h.svc.Pool().QueryRow(ctx,
		`INSERT INTO tenants (name, slug, status, plan) VALUES ($1, $2, 'active', 'enterprise')
		 ON CONFLICT (slug) DO NOTHING
		 RETURNING id::text`,
		req.TenantName, req.TenantSlug).Scan(&tenantIDStr)
	if err != nil {
		// (#317 R131, sa-245) ON CONFLICT DO NOTHING returns no row when the
		// tenant slug already exists (resume-install: tenant present, zero
		// live users) - resolve the existing id instead of a 500.
		if errors.Is(err, pgx.ErrNoRows) {
			serr := h.svc.Pool().QueryRow(ctx,
				`SELECT id::text FROM tenants WHERE slug = $1`, req.TenantSlug).Scan(&tenantIDStr)
			if serr != nil {
				slog.Error("bootstrap: failed to resolve existing tenant", "error", serr)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create tenant"})
				return
			}
		} else {
			slog.Error("bootstrap: failed to create tenant", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create tenant"})
			return
		}
	}
	tenantID, _ := uuid.Parse(tenantIDStr)

	// Inject tenant context for CreateUser
	ctx = tenant.WithContext(ctx, &tenant.Context{TenantID: tenantID})

	// 2. Create admin user via IdentityService.
	user, err := h.svc.CreateUser(ctx, &domain.CreateUserInput{
		TenantID:    tenantID,
		Username:    req.AdminUsername,
		Email:       req.AdminEmail,
		Password:    req.AdminPassword,
		DisplayName: req.AdminUsername,
	})
	if err != nil {
		slog.Error("bootstrap: failed to create admin user", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create admin user"})
		return
	}

	// (#318 R132) every step below the CreateUser guard is FATAL with
	// compensation: CreateUser is the row the userCount>0 self-disable guard
	// counts, so leaving a half-granted admin behind (previously the
	// credential/roles/grant errors were swallowed and the handler still
	// returned Success:true) bricks the instance - bootstrap permanently
	// 409s while the admin has no role/credential. On failure we delete the
	// just-created user rows so a retry is possible.
	compensate := func(stage string, ferr error) {
		slog.Error("bootstrap: "+stage+" failed - compensating (deleting admin user) so bootstrap can retry", "error", ferr)
		// (sa-251) mirror the IdentityService.CreateUser compensate: the
		// deletes must outlive the request (the request ctx is often the
		// REASON the primary path failed - pgx rejects Exec on a canceled
		// ctx), and user_emails MUST be swept too - its email is GLOBALLY
		// unique across tenants, so an orphan row makes every retry with
		// the same admin email fail inside CreateUser forever. The quota
		// unit ClaimUsage reserved is released as well.
		cctx := context.WithoutCancel(ctx)
		p := h.svc.Pool()
		sweep := []string{
			`DELETE FROM user_roles WHERE user_id = $1`,
			`DELETE FROM credentials WHERE user_id = $1`,
			`DELETE FROM user_emails WHERE user_id = $1`,
			`DELETE FROM users WHERE id = $1`,
		}
		for _, q := range sweep {
			if _, delErr := p.Exec(cctx, q, user.ID); delErr != nil {
				slog.Error("bootstrap: compensation step failed (row may remain - retry may hit unique constraints)", "query", q, "user_id", user.ID, "error", delErr)
			}
		}
		if h.quotaRepo != nil {
			if relErr := h.quotaRepo.IncrementUsage(cctx, tenantID.String(), "user_count", -1); relErr != nil {
				slog.Warn("bootstrap: quota claim release failed", "tenant_id", tenantID, "error", relErr)
			}
		}
	}

	// 3. Insert credential for admin user (Argon2id hash).
	hash, err := crypto.HashPassword(req.AdminPassword)
	if err != nil {
		slog.Error("bootstrap: failed to hash password", "error", err)
		compensate("password hash", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to hash password"})
		return
	}
	if _, err = h.svc.Pool().Exec(ctx,
		`INSERT INTO credentials (tenant_id, user_id, type, identifier, secret, enabled)
		 VALUES ($1, $2, 'password', $3, $4, true)
		 ON CONFLICT DO NOTHING`,
		tenantID, user.ID, req.AdminUsername, hash); err != nil {
		compensate("credential insert", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create admin credential"})
		return
	}

	// 4. Create default roles + assign admin role via direct SQL.
	if _, err = h.svc.Pool().Exec(ctx,
		`INSERT INTO roles (tenant_id, key, name, description, system_role)
		 VALUES
		   ($1, 'tenant:admin', 'Administrator', 'Full system access', true),
		   ($1, 'viewer', 'Viewer', 'Read-only access to resources', true),
		   ($1, 'user', 'User', 'Standard user with self-service access', true)
		 ON CONFLICT DO NOTHING`,
		tenantID); err != nil {
		compensate("roles insert", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create default roles"})
		return
	}

	var roleIDStr string
	if err := h.svc.Pool().QueryRow(ctx,
		`SELECT id::text FROM roles WHERE tenant_id = $1 AND key = 'tenant:admin'`, tenantID).Scan(&roleIDStr); err != nil || roleIDStr == "" {
		if err == nil {
			err = fmt.Errorf("admin role row missing after insert")
		}
		compensate("admin role lookup", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to resolve admin role"})
		return
	}

	roleID, _ := uuid.Parse(roleIDStr)
	if _, err = h.svc.Pool().Exec(ctx,
		// (#961 family, R60) 'tenant' is not in the user_roles.scope_type
		// PG ENUM - the grant always failed with 22P01 (admin bootstrap
		// ended in compensated 500). 'organization' + tenantID matches the
		// policy-side canon (scope_id carries the tenant UUID).
		`INSERT INTO user_roles (user_id, role_id, scope_type, scope_id, granted_by)
		 VALUES ($1, $2, 'organization', $3, $4)
		 ON CONFLICT DO NOTHING`,
		user.ID, roleID, tenantID, user.ID); err != nil {
		compensate("admin role grant", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to grant admin role"})
		return
	}

	// (R133 sa-252/sa-254) seed role_permissions for the bootstrap roles -
	// the gateway twin (integration_handlers.go) does this and its comment
	// documents why: without it "admin login produces a JWT with empty
	// permissions array - all API calls return 403". This identity path is
	// reachable by direct :8081 callers (OpenAPI documents the endpoint)
	// and previously produced a locked-out admin. Tenant-scoped (unlike the
	// gateway's cross-tenant seed) and idempotent. EnsureSystemPermissions
	// is run by the auth service in multi-service deploys; run it here too
	// so a standalone identity has the permission catalog to reference.
	if perr := rbac.EnsureSystemPermissions(ctx, rbac.NewPgxPool(h.svc.Pool())); perr != nil {
		slog.Error("bootstrap: failed to ensure permission catalog", "error", perr)
	}
	// (sa-255) FATAL like every other post-user step: a swallowed seed
	// failure reproduces the exact trap this seeding closes (Success:true +
	// bootstrap self-locked over a permission-less admin). Idempotent, so
	// retrying after compensation is safe. Note the key mapping:
	// DefaultRolePermissionKeys covers {tenant:admin, tenant:auditor,
	// user:self, platform:admin} while THIS bootstrap creates
	// {tenant:admin, viewer, user} - only tenant:admin intersects. viewer is
	// seeded separately below as the read-only set (design: viewer = all
	// action='read' permissions); user maps onto the user:self set.
	defRPK := rbac.DefaultRolePermissionKeys()
	seedRoles := map[string][]string{
		"tenant:admin": defRPK["tenant:admin"],
		"user":         defRPK["user:self"],
	}
	// (#449 R236 sa-100) was a per-key Exec loop (10-30 round trips);
	// set-based instead: one round trip per role via UNNEST. Clause order
	// matters: UNNEST must PRECEDE the JOIN whose ON references u.pk (an
	// ON clause only sees aliases to its left - sa-101 caught the initial
	// forward reference as invalid SQL).
	for roleKey, permKeys := range seedRoles {
		if _, serr := h.svc.Pool().Exec(ctx,
			`INSERT INTO role_permissions (role_id, permission_id)
			 SELECT r.id, p.id
			 FROM roles r
			 CROSS JOIN UNNEST($2::text[]) AS u(pk)
			 JOIN permissions p ON p.key = u.pk
			 WHERE r.tenant_id = $1 AND r.key = $3
			 ON CONFLICT DO NOTHING`,
			tenantID, permKeys, roleKey); serr != nil {
			compensate("role-permission seed", serr)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to seed role permissions"})
			return
		}
	}
	// Viewer = read-only administrator by design: seed every action='read'
	// permission. Exec failures are fatal for the same reason as above.
	if _, serr := h.svc.Pool().Exec(ctx,
		`INSERT INTO role_permissions (role_id, permission_id)
		 SELECT r.id, p.id FROM roles r, permissions p
		 WHERE r.tenant_id = $1 AND r.key = 'viewer' AND p.action = 'read'
		 ON CONFLICT DO NOTHING`,
		tenantID); serr != nil {
		compensate("viewer role-permission seed", serr)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to seed role permissions"})
		return
	}
	// (sa-255) verify the admin grant actually landed rows - a silent 0-row
	// Exec (e.g. catalog mismatch) must not pass: that is the original trap.
	var adminPermCount int
	if verr := h.svc.Pool().QueryRow(ctx,
		`SELECT count(*) FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
		 WHERE r.tenant_id = $1 AND r.key = 'tenant:admin'`, tenantID).Scan(&adminPermCount); verr != nil || adminPermCount == 0 {
		if verr == nil {
			verr = fmt.Errorf("tenant:admin role has zero role_permissions after seeding")
		}
		compensate("role-permission seed verification", verr)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to seed role permissions"})
		return
	}
	slog.Info("bootstrap: seeded default role-permission assignments", "admin_permissions", adminPermCount)

	// Save WebAuthn config if provided during bootstrap
	if req.WebAuthnRPID != "" || len(req.WebAuthnRPOrigins) > 0 {
		waConfig, _ := json.Marshal(map[string]any{
			"rp_id":           req.WebAuthnRPID,
			"rp_origins":      req.WebAuthnRPOrigins,
			"rp_display_name": "GGID",
		})
		// (#809 R42) The WebAuthn config is operator-provided bootstrap input;
		// swallowing the write failure left bootstrap "successful" while
		// passkey login was silently broken with no trace. The neighbouring
		// initialized-flag write logs instead of swallowing - same rule here,
		// except this input is explicit operator intent, so failure fails the
		// bootstrap honestly.
		if _, waErr := h.svc.Pool().Exec(ctx, `
			INSERT INTO sys_config (key, value, updated_by)
			VALUES ('webauthn_config', $1, $2)
			ON CONFLICT (key) DO UPDATE SET value = $1, updated_at = NOW(), updated_by = $2`,
			waConfig, user.ID); waErr != nil {
			slog.Error("bootstrap: failed to persist webauthn config", "error", waErr, "user", user.ID)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to persist webauthn config"})
			return
		}
	}

	// Mark system as initialized (best-effort: handleSystemInitialized counts
	// users/tenants rows, not this key - but log it instead of swallowing).
	if _, err = h.svc.Pool().Exec(ctx, `
		INSERT INTO sys_config (key, value) VALUES ('system_config', '{"initialized": true, "bootstrap_completed": true}')
		ON CONFLICT (key) DO UPDATE SET value = '{"initialized": true, "bootstrap_completed": true}'`); err != nil {
		slog.Error("bootstrap: failed to write sys_config initialized flag", "error", err)
	}

	slog.Info("bootstrap: system initialized", "tenant", tenantIDStr, "user", user.ID.String())
	// (#317 R131, sa-245) the sysInit cache can hold a 30s-old false right
	// through a successful bootstrap - the login page would report
	// not-initialized for up to 30s after the system was initialized.
	sysInitCacheMu.Lock()
	sysInitCacheAt = time.Time{}
	sysInitCacheMu.Unlock()

	writeJSON(w, http.StatusCreated, BootstrapResponse{
		TenantID: tenantIDStr,
		UserID:   user.ID.String(),
		Success:  true,
	})
}

// unused but kept for reference
var _ = context.Background
var _ = strings.TrimSpace

// --- Tenant CRUD ---

// handleTenantCRUD handles GET /api/v1/tenants (list), POST /api/v1/tenants (create),
// GET /api/v1/tenants/{id} (detail), DELETE /api/v1/tenants/{id} (delete).
func (h *HTTPHandler) handleTenantCRUD(w http.ResponseWriter, r *http.Request) {
	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database not available"})
		return
	}

	// Dispatch: /api/v1/tenants vs /api/v1/tenants/{id}
	path := strings.TrimRight(r.URL.Path, "/")
	if path == "/api/v1/tenants" {
		switch r.Method {
		case http.MethodGet:
			h.tenantList(w, r)
		case http.MethodPost:
			h.tenantCreate(w, r)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
		return
	}

	// /api/v1/tenants/{id}
	tenantID := strings.TrimPrefix(path, "/api/v1/tenants/")
	if tenantID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tenant_id required"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.tenantDetail(w, r, tenantID)
	case http.MethodDelete:
		h.tenantDelete(w, r, tenantID)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// tenantBoundaryOK returns true if the caller may access the given target
// tenant: either the request is same-tenant (X-Tenant-ID header matches the
// target UUID) or the caller holds platform:admin (gateway-injected
// X-Scopes, with legacy X-User-Role fallback matching tenantList).
// Fail-closed: missing header + no platform:admin → denied.
func tenantBoundaryOK(r *http.Request, targetTenantID string) bool {
	if headerTenant := r.Header.Get("X-Tenant-ID"); headerTenant != "" && headerTenant == targetTenantID {
		return true
	}
	for _, s := range strings.Split(r.Header.Get("X-Scopes"), ",") {
		if strings.TrimSpace(s) == "platform:admin" {
			return true
		}
	}
	for _, role := range strings.Split(r.Header.Get("X-User-Role"), ",") {
		role = strings.TrimSpace(role)
		// (#462 R257) 'Platform Administrator' display-name literal
		// dropped: the gateway never writes it (jwt_claims.go mirrors
		// scope strings only), so it was dead vocabulary serving only
		// in-cluster header forgers (#233 class).
		if role == "platform:admin" {
			return true
		}
	}
	return false
}

func (h *HTTPHandler) tenantList(w http.ResponseWriter, r *http.Request) {
	// P1-4: Non-platform-admins can only see their own tenant.
	// (#620 R41) unsigned plural fallback removed (see policy http.go note).
	roles := r.Header.Get("X-User-Role")
	isPlatformAdmin := false
	for _, r := range strings.Split(roles, ",") {
		r = strings.TrimSpace(r)
		// (#462 R257) display-name literal dropped (dead vocab, forgeable
		// via raw headers in-cluster).
		if r == "platform:admin" {
			isPlatformAdmin = true
			break
		}
	}

	// (#200 R78): the platform-admin branch used to return the ENTIRE
	// tenants table - CIAM B2B self-registration grows it organically, so
	// the response was O(all tenants) with no way to paginate.
	query, args := buildTenantListQuery(isPlatformAdmin, r.Header.Get("X-Tenant-ID"), r.URL.Query().Get("page"), r.URL.Query().Get("page_size"))
	if query == "" {
		// SECURITY: non-admin without tenant header fails closed to empty.
		writeJSON(w, http.StatusOK, map[string]any{"tenants": []any{}, "count": 0})
		return
	}

	rows, err := h.svc.Pool().Query(r.Context(), query, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to query tenants"})
		return
	}
	defer rows.Close()

	tenants := []map[string]any{}
	corpusTotal := 0
	for rows.Next() {
		var id, name, slug, plan, status string
		var maxUsers int
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&id, &name, &slug, &plan, &status, &maxUsers, &createdAt, &updatedAt, &corpusTotal); err != nil {
			continue
		}
		tenants = append(tenants, map[string]any{
			"id":         id,
			"tenant_id":  id,
			"name":       name,
			"slug":       slug,
			"plan":       plan,
			"status":     status,
			"max_users":  maxUsers,
			"created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		writeJSONError(w, http.StatusInternalServerError, "failed to list tenants")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"tenants": tenants,
		"total":   corpusTotal, // (#362): true corpus count, not rows-in-page
	})
}

func (h *HTTPHandler) tenantCreate(w http.ResponseWriter, r *http.Request) {
	// (#959 R59) tenantDelete carries the R227 platform gate; create was
	// the ungated twin - any direct-connect caller could mint tenants and
	// self-assign the enterprise plan (entitlement bypass).
	if !hasPlatformAdminScope(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform admin scope required"})
		return
	}
	var req struct {
		Name        string `json:"name"`
		Slug        string `json:"slug"`
		DisplayName string `json:"display_name"`
		Plan        string `json:"plan"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	// (#317 R131) validate against the DDL (001_all_up.sql): name
	// VARCHAR(100), slug VARCHAR(50) with a slug charset, plan is the
	// tenant_plan enum - overflow/bad-enum hits were generic 500s.
	if len(req.Name) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name too long (max 100)"})
		return
	}
	if req.Slug != "" && !tenantSlugPattern.MatchString(req.Slug) { // (#470 R263) hoisted
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "slug must match ^[a-z0-9][a-z0-9-]{0,48}$"})
		return
	}
	switch req.Plan {
	case "", "free", "pro", "enterprise":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "plan must be one of free, pro, enterprise"})
		return
	}

	// Auto-generate slug from name
	if req.Slug == "" {
		req.Slug = strings.ToLower(strings.TrimSpace(req.Name))
		req.Slug = strings.Map(func(c rune) rune {
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
				return c
			}
			return '-'
		}, req.Slug)
		req.Slug = strings.Trim(req.Slug, "-")
		if len(req.Slug) > 50 {
			req.Slug = req.Slug[:50]
		}
	}
	if req.Plan == "" {
		req.Plan = "free"
	}

	var tenantID string
	err := h.svc.Pool().QueryRow(r.Context(), `
		INSERT INTO tenants (name, slug, plan, status) VALUES ($1, $2, $3, 'active')
		RETURNING id::text`, req.Name, req.Slug, req.Plan).Scan(&tenantID)
	if err != nil {
		// Unique violation on slug → 409 Conflict, not 500 (R131 P2-1).
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("tenant slug '%s' already exists", req.Slug))
			return
		}
		// (#317 R131) string-length overflow / bad enum value are client
		// errors, not server faults.
		if errors.As(err, &pgErr) && (pgErr.Code == "22001" || pgErr.Code == "22P02") {
			writeJSONError(w, http.StatusBadRequest, "invalid tenant field (length or plan)")
			return
		}
		slog.Error("tenant create: DB error", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to create tenant")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"tenant_id": tenantID,
		"id":        tenantID,
		"name":      req.Name,
		"slug":      req.Slug,
		"plan":      req.Plan,
		"status":    "active",
	})
}

func (h *HTTPHandler) tenantDetail(w http.ResponseWriter, r *http.Request, tenantID string) {
	// SECURITY (R227 P1): Only platform:admin or same-tenant callers.
	callerTID := r.Header.Get("X-Tenant-ID")
	isPlatformAdmin := hasPlatformAdminScope(r)
	if !isPlatformAdmin && callerTID != tenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-tenant access denied"})
		return
	}
	var id, name, slug, plan, status string
	var maxUsers int
	var createdAt, updatedAt time.Time
	err := h.svc.Pool().QueryRow(r.Context(), `
		SELECT id::text, name, slug, plan::text, status::text, max_users, created_at, updated_at
		FROM tenants WHERE id::text = $1 OR slug = $1`, tenantID).Scan(
		&id, &name, &slug, &plan, &status, &maxUsers, &createdAt, &updatedAt)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}
	// SECURITY (R227 P1-1): tenant detail is tenant-scoped — a caller may
	// only read their own tenant (X-Tenant-ID header) unless platform:admin.
	// tenantList already filters; the {id} detail path was missing this.
	if !tenantBoundaryOK(r, id) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-tenant access requires platform:admin scope"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":  id,
		"id":         id,
		"name":       name,
		"slug":       slug,
		"plan":       plan,
		"status":     status,
		"max_users":  maxUsers,
		"created_at": createdAt,
		"updated_at": updatedAt,
	})
}

func (h *HTTPHandler) tenantDelete(w http.ResponseWriter, r *http.Request, tenantID string) {
	// SECURITY (R227 P0): Only platform:admin can delete tenants.
	if !hasPlatformAdminScope(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform:admin scope required to delete tenants"})
		return
	}
	// Prevent deleting the default (bootstrap) tenant
	if tenantID == "default" || tenantID == defaultTenantID().String() {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cannot delete default tenant"})
		return
	}

	// P1-4: Cascade cleanup all tenant data before deleting the tenant row.
	tx, err := h.svc.Pool().Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to begin transaction"})
		return
	}
	defer tx.Rollback(r.Context())

	// Resolve tenant UUID (may have been passed as slug)
	var tenantUUID string
	err = tx.QueryRow(r.Context(), `SELECT id::text FROM tenants WHERE id::text = $1 OR slug = $1`, tenantID).Scan(&tenantUUID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}

	// SECURITY (R227 P0): cross-tenant delete is forbidden — the caller may
	// only delete their own tenant (X-Tenant-ID header == target) unless
	// platform:admin. Without this, any tenant admin could delete arbitrary
	// tenants (cascade wipes users/roles/credentials).
	if !tenantBoundaryOK(r, tenantUUID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-tenant delete requires platform:admin scope"})
		return
	}

	// (#HIGH-1) users, user_emails, oauth_clients, mfa_devices, ... carry
	// FORCE ROW LEVEL SECURITY (001/036). Without the tenant GUC every policy
	// evaluates to NULL and the wipe would delete zero rows silently. Scope
	// the transaction to the tenant being wiped (set_config local = tx-only).
	if _, err := tx.Exec(r.Context(), "SELECT set_config('app.tenant_id', $1, true)", tenantUUID); err != nil {
		slog.Error("tenant delete: failed to set tenant RLS context", "tenant", tenantUUID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "tenant cleanup failed"})
		return
	}

	// Delete all tenant-scoped data
	// (#379 R187 sa-128/sa-130) the user-owned prefix derives from
	// repository.UserOwnedTables - this copy previously missed
	// scim_group_members/oidc_refresh_tokens/oidc_id_tokens (orphaning live
	// token rows) and swallowed EVERY per-table error with `continue`,
	// so lock/RLS denials silently skipped cleanup. Now only a genuinely
	// missing table (42P01) is skippable; everything else fails the wipe.
	// (#HIGH-1) user_roles / password_history / email_verification_tokens /
	// user_emails have no tenant_id column: they are wiped through the
	// tenant's users instead, so this prefix MUST run before `users` is
	// deleted below (it does - the list order is preserved).
	tenantTables := make([]struct{ name, sql string }, 0, len(repository.UserOwnedTables)+8)
	for _, t := range repository.UserOwnedTables {
		tenantTables = append(tenantTables, struct{ name, sql string }{t.Name, t.DeleteByTenantSQL()})
	}
	tenantTables = append(tenantTables, []struct{ name, sql string }{
		{"oauth_clients", `DELETE FROM oauth_clients WHERE tenant_id = $1::uuid`},
		{"role_permissions", `DELETE FROM role_permissions WHERE role_id IN (SELECT id FROM roles WHERE tenant_id = $1::uuid)`},
		{"audit_events", `DELETE FROM audit_events WHERE tenant_id = $1::uuid`},
		{"roles", `DELETE FROM roles WHERE tenant_id = $1::uuid`},
		{"user_external_identities", `DELETE FROM user_external_identities WHERE tenant_id = $1::uuid`},
		{"users", `DELETE FROM users WHERE tenant_id = $1::uuid`},
		{"conditional_access_store", `DELETE FROM conditional_access_store WHERE tenant_id = $1::uuid`},
		{"tenant_branding", `DELETE FROM tenant_branding WHERE tenant_id = $1::uuid`},
	}...)
	for _, t := range tenantTables {
		if _, err := tx.Exec(r.Context(), t.sql, tenantUUID); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
				// table genuinely absent in this deployment - safe to skip
				continue
			}
			slog.Error("tenant delete: cleanup failed", "table", t.name, "tenant", tenantUUID, "error", err)
			tx.Rollback(r.Context())
			// (#HIGH-1) generic body - the table name is in the server log only
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "tenant cleanup failed"})
			return
		}
	}

	// Finally delete the tenant itself. This one must succeed — failure
	// here would leave an orphaned tenant with all data wiped (R133 P2-3).
	if _, err := tx.Exec(r.Context(), `DELETE FROM tenants WHERE id = $1::uuid`, tenantUUID); err != nil {
		slog.Error("tenant delete: failed to delete tenant row", "tenant", tenantUUID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete tenant"})
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to commit tenant deletion"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// buildTenantListQuery (#200 R78): SQL for tenantList. Platform admins get
// paginated access to all tenants (LIMIT capped at 500, offset pagination);
// everyone else is pinned to their own tenant (fail-closed on missing
// header: returns empty query).
func buildTenantListQuery(isPlatformAdmin bool, headerTID, pageStr, pageSizeStr string) (string, []interface{}) {
	// (#362 R171) COUNT(*) OVER() carries the FULL corpus total through
	// the paginated window - the old response emitted total=len(page rows),
	// hiding every tenant past page 1 from paginators (and the console
	// admin page, which fetches without page params).
	query := `SELECT id::text, name, slug, plan::text, status::text, max_users, created_at, updated_at, COUNT(*) OVER() FROM tenants`
	args := []interface{}{}
	if !isPlatformAdmin {
		if headerTID == "" {
			return "", nil
		}
		query += ` WHERE id::text = $1`
		args = append(args, headerTID)
	}
	query += ` ORDER BY created_at DESC`
	if isPlatformAdmin {
		page := parseIntDefault(pageStr, 1)
		// (#R191 sa-142 below-bar) a huge page (e.g. MaxInt64) makes
		// (page-1)*pageSize wrap int64 negative -> PG 'OFFSET must not be
		// negative' -> 500. Same class the audit tree fixed at its http.go;
		// clamp the page to a sane maximum instead of trusting the caller.
		if page > 1_000_000 {
			page = 1_000_000
		}
		pageSize := parseIntDefault(pageSizeStr, 100)
		if pageSize > 500 {
			pageSize = 500
		}
		args = append(args, pageSize, (page-1)*pageSize)
		query += ` LIMIT $` + strconv.Itoa(len(args)-1) + ` OFFSET $` + strconv.Itoa(len(args))
	}
	return query, args
}

// parseIntDefault parses an integer query param, returning def when empty
// or malformed (#200 R78).
func parseIntDefault(v string, def int) int {
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}
