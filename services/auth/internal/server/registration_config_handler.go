package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// domainRe (#782 F4 R32) validates a hostname-shaped allowed_domain entry:
// alnum/hyphen labels separated by dots, no scheme/path (RFC 1035 subset).
var domainRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*\.?$`)

// RegistrationConfig controls per-tenant self-registration behavior.
type RegistrationConfig struct {
	TenantID            string   `json:"tenant_id"`
	Enabled             bool     `json:"enabled"`
	AllowedDomains      []string `json:"allowed_domains,omitempty"`
	DefaultRole         string   `json:"default_role,omitempty"`
	RequireVerification bool     `json:"require_email_verification"`
}

// registrationConfigRepo manages per-tenant registration settings in PG.
type registrationConfigRepo struct {
	pool *pgxpool.Pool
}

// registrationConfigStore is the storage contract the handlers need (the PG
// repo satisfies it; unit tests use fakes).
type registrationConfigStore interface {
	Get(ctx context.Context, tenantID string) (*RegistrationConfig, error)
	Upsert(ctx context.Context, cfg *RegistrationConfig) error
}

// NewRegistrationConfigRepo creates a registration config repo from a pool.
func NewRegistrationConfigRepo(pool *pgxpool.Pool) *registrationConfigRepo {
	return &registrationConfigRepo{pool: pool}
}

func (r *registrationConfigRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS tenant_registration_config (
			tenant_id TEXT PRIMARY KEY,
			enabled BOOLEAN NOT NULL DEFAULT false,
			allowed_domains TEXT[] NOT NULL DEFAULT '{}',
			default_role TEXT NOT NULL DEFAULT 'viewer',
			require_email_verification BOOLEAN NOT NULL DEFAULT true,
			updated_at TIMESTAMPTZ DEFAULT now()
		);
	`)
	return err
}

func (r *registrationConfigRepo) Get(ctx context.Context, tenantID string) (*RegistrationConfig, error) {
	if r.pool == nil {
		return nil, nil
	}
	cfg := &RegistrationConfig{TenantID: tenantID}
	err := r.pool.QueryRow(ctx,
		`SELECT enabled, allowed_domains, default_role, require_email_verification
		 FROM tenant_registration_config WHERE tenant_id = $1`,
		tenantID).Scan(&cfg.Enabled, &cfg.AllowedDomains, &cfg.DefaultRole, &cfg.RequireVerification)
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func (r *registrationConfigRepo) Upsert(ctx context.Context, cfg *RegistrationConfig) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO tenant_registration_config (tenant_id, enabled, allowed_domains, default_role, require_email_verification, updated_at)
		 VALUES ($1, $2, $3, $4, $5, now())
		 ON CONFLICT (tenant_id) DO UPDATE SET
		   enabled = EXCLUDED.enabled,
		   allowed_domains = EXCLUDED.allowed_domains,
		   default_role = EXCLUDED.default_role,
		   require_email_verification = EXCLUDED.require_email_verification,
		   updated_at = now()`,
		cfg.TenantID, cfg.Enabled, cfg.AllowedDomains, cfg.DefaultRole, cfg.RequireVerification)
	return err
}

// IsDomainAllowed checks if the email domain is in the allowed list.
// If allowed_domains is empty, all domains are permitted.
func (c *RegistrationConfig) IsDomainAllowed(email string) bool {
	if len(c.AllowedDomains) == 0 {
		return true
	}
	// Extract domain from email
	at := -1
	for i := len(email) - 1; i >= 0; i-- {
		if email[i] == '@' {
			at = i
			break
		}
	}
	if at == -1 || at == len(email)-1 {
		return false
	}
	domain := email[at+1:]
	for _, allowed := range c.AllowedDomains {
		// DNS names are case-insensitive; admin-entered "Example.com" must match user@example.com.
		if strings.EqualFold(domain, allowed) {
			return true
		}
	}
	return false
}

// selfRegistrationConfig loads the tenant's self-registration policy for the
// public register endpoint. Nil means "closed": no store, no row, a lookup
// error, or enabled=false all deny (fail-closed, off by default).
func (h *Handler) selfRegistrationConfig(ctx context.Context, tenantID string) *RegistrationConfig {
	if h.registrationConfigRepo == nil {
		return nil
	}
	cfg, err := h.registrationConfigRepo.Get(ctx, tenantID)
	if err != nil || cfg == nil || !cfg.Enabled {
		return nil
	}
	return cfg
}

// SetRegistrationConfigRepo wires the registration config repository.
func (h *Handler) SetRegistrationConfigRepo(repo *registrationConfigRepo) {
	h.registrationConfigRepo = repo
}

// GET  /api/v1/auth/registration/config?tenant_id=X
// PUT  /api/v1/auth/registration/config
// POST /api/v1/auth/registration/config  (alias for PUT)
func (h *Handler) handleRegistrationConfig(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R42 P1-3): admin scope required for registration config
	// management (prevents disabling email verification, tampering with
	// domain allowlist, or setting high-privilege default_role).
	// Defense-in-depth: gateway defaultAdminPrefixes also enforces this.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.getRegistrationConfig(w, r)
	case http.MethodPut, http.MethodPost:
		h.updateRegistrationConfig(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *Handler) getRegistrationConfig(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R36 P1): Use gateway-verified X-Tenant-ID header only.
	// Query param ?tenant_id= allowed arbitrary cross-tenant reads (BOLA).
	tenantID := r.Header.Get("X-Tenant-ID")
	if tenantID == "" {
		writeError(w, http.StatusForbidden, "X-Tenant-ID header required")
		return
	}

	if h.registrationConfigRepo == nil {
		// Default: registration disabled
		writeJSON(w, http.StatusOK, &RegistrationConfig{
			TenantID: tenantID, Enabled: false, DefaultRole: "viewer",
			RequireVerification: true,
		})
		return
	}

	cfg, err := h.registrationConfigRepo.Get(r.Context(), tenantID)
	if err != nil || cfg == nil {
		// Return default config (registration disabled for security)
		writeJSON(w, http.StatusOK, &RegistrationConfig{
			TenantID: tenantID, Enabled: false, DefaultRole: "viewer",
			RequireVerification: true,
		})
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (h *Handler) updateRegistrationConfig(w http.ResponseWriter, r *http.Request) {
	// SECURITY (R36 P1): tenant from authenticated header only — body
	// tenant_id is ignored to prevent cross-tenant config tampering.
	tenantID := r.Header.Get("X-Tenant-ID")
	if tenantID == "" {
		writeError(w, http.StatusForbidden, "X-Tenant-ID header required")
		return
	}

	var req RegistrationConfig
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.TenantID = tenantID
	if req.DefaultRole == "" {
		req.DefaultRole = "viewer"
	}
	// allowed_domains is NOT NULL text[] in PG. A body that omits the field
	// (e.g. a GET response round-tripped, where omitempty drops the empty
	// array) decodes to a nil slice, which pgx sends as NULL -> constraint
	// violation -> 500. An absent list means "no allowlist".
	if req.AllowedDomains == nil {
		req.AllowedDomains = []string{}
	}
	// (#782 F4 R32) default_role was any string (dead column today, but
	// persisted and echoed); enum now. allowed_domains got no format or
	// count validation.
	switch req.DefaultRole {
	case "viewer", "user", "admin":
	default:
		writeError(w, http.StatusBadRequest, "default_role must be one of viewer|user|admin")
		return
	}
	if len(req.AllowedDomains) > 32 {
		writeError(w, http.StatusBadRequest, "too many allowed_domains (max 32)")
		return
	}
	for _, d := range req.AllowedDomains {
		if len(d) > 253 {
			writeError(w, http.StatusBadRequest, "allowed domain too long (max 253): "+d)
			return
		}
		if !domainRe.MatchString(d) {
			writeError(w, http.StatusBadRequest, "allowed domain must be a valid hostname: "+d)
			return
		}
	}

	if h.registrationConfigRepo != nil {
		if err := h.registrationConfigRepo.Upsert(r.Context(), &req); err != nil {
			log.Printf("registration config upsert failed (tenant %s): %v", tenantID, err)
			writeError(w, http.StatusInternalServerError, "failed to save registration config")
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "updated",
		"config": &req,
	})
}
