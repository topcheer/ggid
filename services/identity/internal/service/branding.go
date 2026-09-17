package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sync"
	"time"

	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BrandingStore is a DB-backed branding store with in-memory fallback for tests.
// The in-memory map is guarded by mu to prevent data races in concurrent use.
type BrandingStore struct {
	db       *pgxpool.Pool
	mu       sync.RWMutex
	inMemory map[string]*domain.TenantBranding // fallback when db is nil
}

// NewBrandingStore creates a new BrandingStore.
func NewBrandingStore(db *pgxpool.Pool) *BrandingStore {
	return &BrandingStore{db: db, inMemory: make(map[string]*domain.TenantBranding)}
}

// GetBranding retrieves branding config for a tenant from DB.
func (bs *BrandingStore) GetBranding(ctx context.Context, tenantID string) (*domain.TenantBranding, error) {
	if bs.db == nil {
		bs.mu.RLock()
		defer bs.mu.RUnlock()
		if b, ok := bs.inMemory[tenantID]; ok {
			return b, nil
		}
		return domain.DefaultBranding(tenantID), nil
	}

	var b domain.TenantBranding
	var settingsJSON []byte
	err := bs.db.QueryRow(ctx,
		`SELECT tenant_id, COALESCE(config->>'logo_url',''), COALESCE(config->>'favicon_url',''),
		        COALESCE(config->>'primary_color','#2563eb'), COALESCE(config->>'accent_color','#1e40af'),
		        COALESCE(config->>'secondary_color','#1e40af'), COALESCE(config->>'font_family','Inter'),
		        COALESCE((config->>'border_radius')::int, 8), COALESCE(config->>'default_mode','light'),
		        COALESCE(config->>'email_template','default'), COALESCE(config->>'custom_domain','')
		 FROM tenant_branding WHERE tenant_id = $1`, tenantID).Scan(
		&b.TenantID, &b.LogoURL, &b.FaviconURL, &b.PrimaryColor, &b.AccentColor,
		&b.SecondaryColor, &b.FontFamily, &b.BorderRadius, &b.DefaultMode,
		&b.EmailTemplate, &b.CustomDomain)
	if err != nil {
		return domain.DefaultBranding(tenantID), nil
	}
	_ = settingsJSON
	return &b, nil
}

// validateBrandingURL accepts only http(s) URLs of bounded length (#194 R76).
// Branding fields were previously persisted verbatim on both write paths
// (admin PUT and CIAM self-registration), allowing javascript:/data: URLs and
// unbounded strings (a 1MB body -> 1MB per JSONB column).
func validateBrandingURL(field, v string) error {
	if v == "" {
		return nil // optional
	}
	if len(v) > 2048 {
		return fmt.Errorf("%s exceeds 2048 characters", field)
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%s must be an absolute http(s) URL", field)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("%s must use http or https scheme (got %q)", field, u.Scheme)
	}
	return nil
}

var hexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// ValidateBranding is the exported entry (#194 R76 follow-up, sa-25): the
// CIAM handlers write tenant_branding via their own INSERTs and must enforce
// the same gate as the admin PUT path.
func ValidateBranding(b *domain.TenantBranding) error { return validateBranding(b) }

// validateBranding enforces field-level invariants shared by every write path.
func validateBranding(b *domain.TenantBranding) error {
	if err := validateBrandingURL("logo_url", b.LogoURL); err != nil {
		return err
	}
	if err := validateBrandingURL("favicon_url", b.FaviconURL); err != nil {
		return err
	}
	for _, c := range []struct{ name, v string }{
		{"primary_color", b.PrimaryColor}, {"accent_color", b.AccentColor}, {"secondary_color", b.SecondaryColor},
	} {
		if c.v == "" {
			continue
		}
		if !hexColorRe.MatchString(c.v) {
			return fmt.Errorf("%s must be a hex color like #2563eb", c.name)
		}
	}
	if b.BorderRadius < 0 || b.BorderRadius > 24 {
		return fmt.Errorf("border_radius must be between 0 and 24 (got %d)", b.BorderRadius)
	}
	if b.DefaultMode != "" && b.DefaultMode != "light" && b.DefaultMode != "dark" {
		return fmt.Errorf("default_mode must be light or dark (got %q)", b.DefaultMode)
	}
	if len(b.FontFamily) > 255 {
		return fmt.Errorf("font_family exceeds 255 characters")
	}
	if len(b.CustomDomain) > 255 {
		return fmt.Errorf("custom_domain exceeds 255 characters")
	}
	if len(b.EmailTemplate) > 64 {
		return fmt.Errorf("email_template exceeds 64 characters")
	}
	return nil
}

// UpdateBranding creates or updates branding config for a tenant in DB.
func (bs *BrandingStore) UpdateBranding(ctx context.Context, tenantID string, req *domain.TenantBranding) (*domain.TenantBranding, error) {
	// SECURITY (#194 R76): validate BEFORE persisting (shared gate for the
	// admin PUT path and the CIAM self-registration path).
	if err := validateBranding(req); err != nil {
		return nil, fmt.Errorf("invalid branding: %w", err)
	}
	req.TenantID = tenantID
	req.UpdatedAt = time.Now()

	if bs.db == nil {
		bs.mu.Lock()
		defer bs.mu.Unlock()
		bs.inMemory[tenantID] = req
		return req, nil // in-memory fallback
	}

	settings, _ := json.Marshal(map[string]any{
		"logo_url":        req.LogoURL,
		"favicon_url":     req.FaviconURL,
		"primary_color":   req.PrimaryColor,
		"accent_color":    req.AccentColor,
		"secondary_color": req.SecondaryColor,
		"font_family":     req.FontFamily,
		"border_radius":   req.BorderRadius,
		"default_mode":    req.DefaultMode,
		"email_template":  req.EmailTemplate,
		"custom_domain":   req.CustomDomain,
	})

	_, err := bs.db.Exec(ctx,
		`INSERT INTO tenant_branding (tenant_id, config, updated_at) VALUES ($1, $2, $3)
		 ON CONFLICT (tenant_id) DO UPDATE SET config = $2, updated_at = $3`,
		tenantID, settings, req.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("update branding: %w", err)
	}
	return req, nil
}

// brandingTableDDL (#858 R60) extracted to a named const so tests can pin
// the column set: ciam (custom_domain) and audit (custom_domain+css)
// INSERT into this table, and a missing column 42703s every write on
// migration-first databases (the exact drift this DDL realigned with 075).
const brandingTableDDL = `
	CREATE TABLE IF NOT EXISTS tenant_branding (
		id           UUID NOT NULL DEFAULT gen_random_uuid(),
		tenant_id    UUID,
		logo_url     TEXT,
		primary_color TEXT,
		custom_domain TEXT,
		css          TEXT,
		config       JSONB NOT NULL DEFAULT '{}'::jsonb,
		updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		PRIMARY KEY (id)
	);
	CREATE UNIQUE INDEX IF NOT EXISTS tenant_branding_tenant_id_key ON tenant_branding(tenant_id);
`

// EnsureBrandingTable creates the tenant_branding table if it doesn't exist.
func (bs *BrandingStore) EnsureBrandingTable(ctx context.Context) error {
	if bs.db == nil {
		return nil
	}
	_, err := bs.db.Exec(ctx, brandingTableDDL)
	return err
}
