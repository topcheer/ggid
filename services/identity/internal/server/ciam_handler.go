package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/email"
	"github.com/ggid/ggid/pkg/pii"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SelfRegisterRequest is the B2B self-registration payload.
type SelfRegisterRequest struct {
	OrgName      string            `json:"org_name"`
	OrgSize      string            `json:"org_size"`
	Industry     string            `json:"industry"`
	Admin        AdminAccount      `json:"admin"`
	Branding     *RegisterBranding `json:"branding,omitempty"`
	CustomDomain string            `json:"custom_domain,omitempty"`
}

type AdminAccount struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name"`
}

type RegisterBranding struct {
	PrimaryColor string `json:"primary_color"`
	LogoURL      string `json:"logo_url"`
}

// SelfRegisterResponse is returned after successful registration.
type SelfRegisterResponse struct {
	TenantID    string `json:"tenant_id"`
	OrgName     string `json:"org_name"`
	AdminUserID string `json:"admin_user_id"`
	LoginURL    string `json:"login_url"`
	Status      string `json:"status"`
}

// CIAMMetrics aggregates CIAM-relevant metrics.
type CIAMMetrics struct {
	TotalTenants    int    `json:"total_tenants"`
	ActiveTenants   int    `json:"active_tenants"`
	TotalUsers      int    `json:"total_users"`
	MAU             int    `json:"mau"`
	MFACoveragePct  int    `json:"mfa_coverage_pct"`
	Registrations7d int    `json:"registrations_7d"`
	B2BSignups30d   int    `json:"b2b_signups_30d"`
	GeneratedAt     string `json:"generated_at"`
}

// TenantBranding holds per-tenant brand customization.
type TenantBranding struct {
	PrimaryColor string `json:"primary_color"`
	LogoURL      string `json:"logo_url"`
	CustomDomain string `json:"custom_domain,omitempty"`
	CSS          string `json:"css,omitempty"`
}

var (
	tenantBrandingStore   = map[uuid.UUID]*TenantBranding{}
	tenantBrandingStoreMu sync.RWMutex
)

func tenantBrandingStoreLen() int {
	tenantBrandingStoreMu.RLock()
	defer tenantBrandingStoreMu.RUnlock()
	return len(tenantBrandingStore)
}

// handleSelfRegister handles B2B tenant self-registration.
// POST /api/v1/identity/tenants/self-register
//
// Orchestrates: tenant creation → admin user → credential → roles →
// permissions → OAuth client → email verification token.
// All DB writes are best-effort with ON CONFLICT DO NOTHING to be
// idempotent — duplicate requests won't corrupt data.
// SelfRegisterEnabledEnv is the env var that opts the anonymous B2B
// self-registration route in. Default OFF (#MEDIUM-2): the route used to
// be reachable by anyone on the internet and minted a fully enabled admin
// credential for the new tenant - a free tenant-farming primitive (resource
// exhaustion, slug squatting, phishing domain onboarding).
const SelfRegisterEnabledEnv = "IDENTITY_SELF_REGISTER_ENABLED"

// selfRegisterEnabled reads SelfRegisterEnabledEnv (default false). Only
// explicit truthy values enable the route.
func selfRegisterEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(SelfRegisterEnabledEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// handleSelfRegister handles B2B tenant self-registration.
// POST /api/v1/identity/tenants/self-register
//
// Disabled unless IDENTITY_SELF_REGISTER_ENABLED is truthy (default off);
// when disabled the route answers 404 with a generic body so its existence
// is not disclosed. When enabled, both password credentials of the new
// admin user are created DISABLED and only flipped on when the email
// verification token is consumed (see IdentityService.VerifyEmail).
func (h *HTTPHandler) handleSelfRegister(w http.ResponseWriter, r *http.Request) {
	if !selfRegisterEnabled() {
		// Same shape as the mux's own 404 ("404 page not found") so the
		// disabled route is indistinguishable from a non-existent one.
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req SelfRegisterRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.OrgName == "" || req.Admin.Email == "" || req.Admin.Password == "" {
		writeJSONError(w, http.StatusBadRequest, "org_name, admin.email, and admin.password are required")
		return
	}
	if len(req.Admin.Password) > 64 {
		writeJSONError(w, http.StatusBadRequest, "password must be at most 64 characters")
		return
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database not available")
		return
	}
	ctx := r.Context()

	// 1. Create tenant
	slug := strings.ToLower(strings.ReplaceAll(req.OrgName, " ", "-"))
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "tenant-" + uuid.New().String()[:8]
	}
	var tenantIDStr string
	err := pool.QueryRow(ctx,
		`INSERT INTO tenants (name, slug, status, plan)
		 VALUES ($1, $2, 'active', 'free')
		 ON CONFLICT (slug) DO NOTHING
		 RETURNING id::text`,
		req.OrgName, slug).Scan(&tenantIDStr)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// ON CONFLICT DO NOTHING: slug already exists.
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("organization slug '%s' already exists", slug))
		} else {
			slog.Error("B2B register: create tenant failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "failed to create tenant")
		}
		return
	}
	tenantID, _ := uuid.Parse(tenantIDStr)
	ctx = tenant.WithContext(ctx, &tenant.Context{TenantID: tenantID})

	// 2. Create admin user via IdentityService
	adminName := req.Admin.Name
	if adminName == "" {
		adminName = req.Admin.Email
	}
	// (#255 R103 GAP-1, follow-up to 865f4e6f1) full emails are no longer
	// valid usernames (charset rule); derive the local part instead of
	// breaking every B2B self-registration with a swallowed error and an
	// orphan tenant.
	adminUsername := deriveUsernameFromEmail(req.Admin.Email)
	// (#MEDIUM-2) RegisterUser = CreateUser + email verification token; the
	// plaintext token is mailed to the admin (never returned in the body),
	// and no password login is possible until it is consumed.
	var verificationToken string
	user, verificationToken, err := h.svc.RegisterUser(ctx, &domain.CreateUserInput{
		TenantID:    tenantID,
		Username:    adminUsername,
		Email:       req.Admin.Email,
		Password:    req.Admin.Password,
		DisplayName: adminName,
	})
	if err != nil {
		// (#365 R173) this used to log Warn and fall into a bare 409 while
		// the TENANT row (and its slug) stayed committed - every retry hit
		// the slug ON CONFLICT and 409'd forever, permanently poisoning the
		// org name on a PUBLIC surface. CreateUser failure is now FATAL:
		// compensate by deleting the just-created tenant row (CreateUser
		// owns its own repo tx so an outer wrap is impossible - option B),
		// then fail 500 so the client can actually retry.
		slog.Error("B2B register: create admin user failed - compensating tenant", "error", err, "tenant", tenantIDStr)
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusInternalServerError, "failed to create admin user; please retry")
		return
	}
	if user == nil {
		writeJSONError(w, http.StatusConflict, "admin user already exists")
		return
	}

	// 2b. (#MEDIUM-2) disable the username-keyed credential CreateUser just
	// made (CreateUser inserts it enabled) BEFORE any further tenant wiring,
	// so there is no window in which a not-yet-verified admin can log in.
	// Gated rows are tagged in credentials.metadata so VerifyEmail revives
	// exactly these and never an admin-disabled credential.
	// The email-keyed credential in step 3 is inserted disabled outright.
	if _, err := pool.Exec(ctx,
		`UPDATE credentials
		 SET enabled = FALSE, updated_at = NOW(),
		     metadata = COALESCE(metadata, '{}'::jsonb) || '{"email_verification_gated": true}'::jsonb
		 WHERE tenant_id = $1 AND user_id = $2 AND type = 'password'`,
		tenantID, user.ID); err != nil {
		slog.Error("B2B register: disable admin credential failed - compensating tenant", "error", err, "tenant", tenantIDStr)
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusInternalServerError, "failed to store admin credential; please retry")
		return
	}

	// 3. Insert email-keyed credential (username-keyed one comes from
	// CreateUser). (#365) both failure modes used to be swallowed into a
	// 201; hash failure is now fatal (the admin asked for a password we
	// cannot store), Exec error propagates.
	// (#MEDIUM-2) inserted DISABLED - see 2b.
	hash, err := crypto.HashPassword(req.Admin.Password)
	if err != nil {
		slog.Error("B2B register: hash password failed", "error", err)
		// (#365 R181) the admin user row already exists - compensate the
		// tenant like step 2 so the slug is not permanently poisoned.
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusInternalServerError, "failed to hash admin password")
		return
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO credentials (tenant_id, user_id, type, identifier, secret, metadata, enabled)
		 VALUES ($1, $2, 'password', $3, $4, '{"email_verification_gated": true}'::jsonb, false)
		 ON CONFLICT DO NOTHING`,
		tenantID, user.ID, req.Admin.Email, hash); err != nil {
		slog.Error("B2B register: credential insert failed", "error", err, "tenant", tenantIDStr)
		// (#365 R181) tenant+user are committed by now; without compensation
		// every retry 409s on the slug forever (the exact #365 poisoning),
		// and the stored admin has no login credential.
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusInternalServerError, "failed to store admin credential; please retry")
		return
	}

	// 4. Create default roles + assign admin. (#365) the admin user used
	// to come back 'active' with NO admin role when seeding silently
	// failed - and the 409-on-retry meant it could never be repaired.
	if err := seedDefaultRoles(ctx, pool, tenantID); err != nil {
		slog.Error("B2B register: seed default roles failed", "error", err, "tenant", tenantIDStr)
		// (#365 R181) uncompensated: a credential-bearing admin with no
		// roles AND a poisoned slug - manual DB surgery only.
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusInternalServerError, "failed to seed roles; please retry")
		return
	}
	if err := assignAdminRole(ctx, pool, tenantID, user.ID); err != nil {
		slog.Error("B2B register: assign admin role failed", "error", err, "tenant", tenantIDStr)
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusInternalServerError, "failed to assign admin role; please retry")
		return
	}

	// 5. Create default OAuth client (ggid-console, public). (#365 R174
	// follow-up, sa-77 note) this INSERT was the last swallowed write in
	// the 6-step flow: a silent failure left the tenant WITHOUT its
	// ggid-console OIDC client - console login broken, unrepairable via
	// retry (slug 409). Propagate: the tenant is created, roles assigned,
	// so a 500 here is actionable (admin can re-run the console-client
	// seed) instead of a silently half-built tenant.
	clientID := "ggid-console"
	if _, err := pool.Exec(ctx,
		`INSERT INTO oauth_clients (id, tenant_id, client_id, client_secret_hash, name, type, grant_types, response_types, scopes, token_endpoint_auth_method, enabled)
		 VALUES ($1, $2, $3, '', 'GGID Console', 'public',
			 ARRAY['authorization_code','refresh_token','password'],
			 ARRAY['code'],
			 ARRAY['openid','profile','email','offline_access'],
			 'none', true)
		 ON CONFLICT (tenant_id, client_id) DO NOTHING`,
		uuid.New(), tenantID, clientID); err != nil {
		slog.Error("B2B register: oauth client seed failed (tenant usable but console client missing - reseed via admin)", "error", err, "tenant", tenantIDStr)
		writeJSONError(w, http.StatusInternalServerError, "tenant created but console client seeding failed - contact administrator")
		return
	}

	// 5b. (#MEDIUM-2) deliver the verification token. Without a mailer the
	// admin could never verify, so the registration is refused (and the
	// tenant compensated) instead of leaving an unusable, locked tenant.
	if h.emailSender == nil {
		slog.Error("B2B register: no email sender configured - compensating tenant", "tenant", tenantIDStr)
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusServiceUnavailable, "self-registration is not configured")
		return
	}
	verifyURL := os.Getenv("IDENTITY_VERIFY_URL")
	if verifyURL == "" {
		verifyURL = "https://ggid.dev/verify-email"
	}
	if err := h.emailSender.Send(ctx, &email.Message{
		From:     os.Getenv("IDENTITY_EMAIL_FROM"),
		To:       []string{req.Admin.Email},
		Subject:  "Verify your email",
		TextBody: "Welcome to " + req.OrgName + ".\n\nVerify your email to activate your administrator account:\n\n" + verifyURL + "?token=" + verificationToken + "\n\nThe link expires in 24 hours. Until verified, password login is disabled.",
		HTMLBody: "<p>Welcome to " + html.EscapeString(req.OrgName) + ".</p><p>Verify your email to activate your administrator account:</p><p><a href=\"" + html.EscapeString(verifyURL) + "?token=" + verificationToken + "\">Verify email</a></p><p>The link expires in 24 hours. Until verified, password login is disabled.</p>",
	}); err != nil {
		slog.Error("B2B register: send verification email failed - compensating tenant", "error", err, "tenant", tenantIDStr)
		compensateTenant(ctx, pool, tenantID, tenantIDStr)
		writeJSONError(w, http.StatusBadGateway, "failed to send verification email; please retry")
		return
	}

	// 6. Store branding if provided
	if req.Branding != nil {
		// SECURITY (#194 R76): this direct INSERT bypassed the BrandingStore
		// validation gate - enforce the same invariants here.
		if err := service.ValidateBranding(&domain.TenantBranding{
			PrimaryColor: req.Branding.PrimaryColor,
			LogoURL:      req.Branding.LogoURL,
			CustomDomain: req.CustomDomain,
		}); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		// (#365 R174 follow-up) cosmetic-only: log loudly instead of
		// swallowing, but do NOT fail the registration over branding.
		if _, err := pool.Exec(ctx,
			`INSERT INTO tenant_branding (tenant_id, primary_color, logo_url, custom_domain)
			 VALUES ($1, $2, $3, $4)
			 ON CONFLICT (tenant_id) DO UPDATE SET primary_color = $2, logo_url = $3, custom_domain = $4`,
			tenantID, req.Branding.PrimaryColor, req.Branding.LogoURL, req.CustomDomain); err != nil {
			slog.Error("B2B register: branding insert failed (cosmetic, tenant proceeds with defaults)", "error", err, "tenant", tenantIDStr)
		}
	}

	slog.Info("B2B self-register complete", "org", req.OrgName, "tenant_id", tenantIDStr, "admin", pii.MaskEmail(req.Admin.Email))

	writeJSON(w, http.StatusCreated, SelfRegisterResponse{
		TenantID:    tenantIDStr,
		OrgName:     req.OrgName,
		AdminUserID: user.ID.String(),
		LoginURL:    "/login",
		Status:      "active",
	})
}

// seedDefaultRoles creates the standard role hierarchy for a new tenant.
// (#365 R173) both helpers now PROPAGATE errors - the old fire-and-forget
// shape could return an 'active' admin with no admin role, unrepairable
// because retry hits the username 409.
// compensationCtx (#393 R202) detaches cleanup work from the request's
// cancellation: the step failure that triggers compensation is very often
// context.Canceled itself (client abort / LB timeout), and pgx would fail
// the DELETE on the same canceled ctx instantly - leaving the tenant row
// committed and the slug permanently 409-poisoned (the exact #365 outcome,
// resurrected precisely when the network is flakiest).
func compensationCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

// compensateTenant deletes the just-created tenant row so a failed B2B
// registration does not permanently poison the org slug (#365 R181:
// steps 3/4a/4b used to 500 without it - every retry hit the slug ON
// CONFLICT and 409'd forever on the PUBLIC self-registration surface).
// CreateUser owns its own repo tx, so an outer transaction is impossible
// (option B, per the step-2 precedent).
func compensateTenant(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, tenantIDStr string) {
	// (#393 R202) the compensation must NOT inherit the request's
	// cancellation - see compensationCtx. Detach like the auth twin's
	// compensateUser (r136 #323).
	compCtx, cancel := compensationCtx(ctx)
	defer cancel()
	if _, delErr := pool.Exec(compCtx, `DELETE FROM tenants WHERE id = $1`, tenantID); delErr != nil {
		// compensation failed: the slug stays occupied; surface it loudly.
		slog.Error("B2B register: tenant compensation DELETE failed (slug stays occupied)", "tenant", tenantIDStr, "error", delErr)
	}
}

func seedDefaultRoles(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) error {
	roles := []struct{ key, name, desc string }{
		{"admin", "Administrator", "Full system access"},
		{"tenant:admin", "Tenant Administrator", "Manage tenant users and settings"},
		{"user", "User", "Standard user access"},
		{"viewer", "Viewer", "Read-only access"},
	}
	for _, role := range roles {
		if _, err := pool.Exec(ctx,
			`INSERT INTO roles (tenant_id, key, name, description, system_role)
			 VALUES ($1, $2, $3, $4, true)
			 ON CONFLICT DO NOTHING`,
			tenantID, role.key, role.name, role.desc); err != nil {
			return fmt.Errorf("seed role %s: %w", role.key, err)
		}
	}
	return nil
}

// assignAdminRole assigns the admin role to a user within a tenant.
func assignAdminRole(ctx context.Context, pool *pgxpool.Pool, tenantID, userID uuid.UUID) error {
	var roleIDStr string
	if err := pool.QueryRow(ctx,
		`SELECT id::text FROM roles WHERE tenant_id = $1 AND key = 'admin'`, tenantID).Scan(&roleIDStr); err != nil {
		return fmt.Errorf("get admin role: %w", err)
	}
	roleID, _ := uuid.Parse(roleIDStr)
	if _, err := pool.Exec(ctx,
		// (#961 family, R60) 'organization' is the ENUM member; 'tenant'
		// made every CIAM admin grant fail with 22P01.
		`INSERT INTO user_roles (user_id, role_id, scope_type, scope_id, granted_by)
		 VALUES ($1, $2, 'organization', $3, $1)
		 ON CONFLICT DO NOTHING`,
		userID, roleID, tenantID); err != nil {
		return fmt.Errorf("assign admin role: %w", err)
	}
	return nil
}

// handleCIAMMetrics returns aggregated CIAM metrics.
// GET /api/v1/identity/ciam/metrics
func (h *HTTPHandler) handleCIAMMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// In production: query tenant count from DB, user count, MFA enrollment, etc.
	// For now returns a structured response ready for DB wiring.
	writeJSON(w, http.StatusOK, CIAMMetrics{
		TotalTenants:    tenantBrandingStoreLen(),
		ActiveTenants:   tenantBrandingStoreLen(),
		TotalUsers:      0,
		MAU:             0,
		MFACoveragePct:  0,
		Registrations7d: 0,
		B2BSignups30d:   0,
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
	})
}

// handleTenantBranding handles brand customization CRUD.
// GET /api/v1/identity/tenants/branding
// PUT /api/v1/identity/tenants/branding
func (h *HTTPHandler) handleTenantBranding(w http.ResponseWriter, r *http.Request) {
	// Extract tenant ID from header (gateway injects X-Tenant-ID).
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "valid X-Tenant-ID header required")
		return
	}

	// (#287 R117) PUT is tenant-wide admin config (login/consent-surface
	// branding - defacement + logo_url phishing primitive); the gateway
	// prefix mechanism is method-blind and would break the public GET the
	// pre-auth login page depends on (openapi_spec.go:419), so the gate
	// lives here, PUT-only.
	if r.Method == http.MethodPut && !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		// Try DB first
		if pool := h.svc.Pool(); pool != nil {
			var b TenantBranding
			err := pool.QueryRow(r.Context(),
				`SELECT COALESCE(primary_color, '#6366f1'), COALESCE(logo_url, ''), COALESCE(custom_domain, ''), COALESCE(css, '') FROM tenant_branding WHERE tenant_id = $1`,
				tenantID).Scan(&b.PrimaryColor, &b.LogoURL, &b.CustomDomain, &b.CSS)
			if err == nil {
				writeJSON(w, http.StatusOK, b)
				return
			}
		}
		// Fallback: in-memory or default
		tenantBrandingStoreMu.RLock()
		branding, ok := tenantBrandingStore[tenantID]
		tenantBrandingStoreMu.RUnlock()
		if !ok {
			branding = &TenantBranding{
				PrimaryColor: "#6366f1",
				LogoURL:      "",
			}
		}
		writeJSON(w, http.StatusOK, branding)

	case http.MethodPut:
		var branding TenantBranding
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&branding); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// SECURITY (#194 R76): validate before BOTH sinks (DB INSERT and the
		// in-memory fallback) - neither was checked before.
		if err := service.ValidateBranding(&domain.TenantBranding{
			PrimaryColor: branding.PrimaryColor,
			LogoURL:      branding.LogoURL,
			CustomDomain: branding.CustomDomain,
		}); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(branding.CSS) > 65536 {
			writeJSONError(w, http.StatusBadRequest, "css exceeds 64KB")
			return
		}
		// Try DB first
		if pool := h.svc.Pool(); pool != nil {
			_, err := pool.Exec(r.Context(), `
				INSERT INTO tenant_branding (tenant_id, primary_color, logo_url, custom_domain, css)
				VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (tenant_id) DO UPDATE SET primary_color = $2, logo_url = $3, custom_domain = $4, css = $5`,
				tenantID, branding.PrimaryColor, branding.LogoURL, branding.CustomDomain, branding.CSS)
			if err != nil {
				slog.Error("CIAM branding update failed", "error", err)
				writeJSONError(w, http.StatusInternalServerError, "branding update failed")
				return
			}
		} else {
			tenantBrandingStoreMu.Lock()
			tenantBrandingStore[tenantID] = &branding
			tenantBrandingStoreMu.Unlock()
		}
		slog.Info("CIAM branding updated", "tenant_id", tenantID, "color", branding.PrimaryColor, "domain", branding.CustomDomain)
		writeJSON(w, http.StatusOK, branding)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
