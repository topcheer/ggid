// Package idpconfig provides per-tenant IdP configuration management.
//
// Each tenant can configure its own Identity Provider settings (SAML, OIDC, LDAP),
// enabling multi-tenant IdP federation without global configuration.
package idpconfig

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// IdPType identifies the identity provider protocol.
type IdPType string

const (
	IdPTypeSAML IdPType = "saml"
	IdPTypeOIDC IdPType = "oidc"
	IdPTypeLDAP IdPType = "ldap"
)

// ErrValidation wraps every caller-fixable input error (bad type, missing
// name, ...). The HTTP layer answers 400 with the wrapped message; anything
// else is treated as an internal error and is not echoed to the client.
var ErrValidation = errors.New("invalid IdP config")

// ErrTenantContext is returned when the caller has no tenant context.
// Mutations and by-id reads fail closed without one (see validateIdPTenant).
var ErrTenantContext = errors.New("tenant context required for IdP config access")

// validationf builds a wrapped ErrValidation.
func validationf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrValidation, fmt.Sprintf(format, args...))
}

// TenantIdPConfig represents per-tenant IdP configuration.
type TenantIdPConfig struct {
	ID         uuid.UUID `json:"id"`
	TenantID   uuid.UUID `json:"tenant_id"`
	IdPType    IdPType   `json:"idp_type"`
	Name       string    `json:"name"`
	ConfigJSON string    `json:"config_json"` // protocol-specific config
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Store is the persistence interface for IdP configs.
type Store interface {
	Create(ctx context.Context, config *TenantIdPConfig) error
	GetByID(ctx context.Context, id uuid.UUID) (*TenantIdPConfig, error)
	ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]*TenantIdPConfig, error)
	Update(ctx context.Context, config *TenantIdPConfig) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// Service manages per-tenant IdP configurations.
type Service struct {
	store Store
}

// NewService creates a new IdP config service.
func NewService(store Store) *Service {
	return &Service{store: store}
}

// Create adds a new IdP configuration for a tenant.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, idpType IdPType, name, configJSON string) (*TenantIdPConfig, error) {
	if tenantID == uuid.Nil {
		return nil, validationf("tenant_id is required")
	}
	if idpType != IdPTypeSAML && idpType != IdPTypeOIDC && idpType != IdPTypeLDAP {
		return nil, validationf("invalid idp_type: %s", idpType)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, validationf("name is required")
	}
	if len(name) > 100 {
		return nil, validationf("name must be at most 100 characters")
	}
	// Mirror UNIQUE(tenant_id, name) for every store implementation.
	existing, err := s.store.ListByTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to create IdP config: %w", err)
	}
	for _, c := range existing {
		if c.Name == name {
			return nil, ErrDuplicate
		}
	}

	now := time.Now()
	cfg := &TenantIdPConfig{
		ID:         uuid.New(),
		TenantID:   tenantID,
		IdPType:    idpType,
		Name:       name,
		ConfigJSON: configJSON,
		Enabled:    true,
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	if err := s.store.Create(ctx, cfg); err != nil {
		return nil, fmt.Errorf("failed to create IdP config: %w", err)
	}
	return cfg, nil
}

// Get retrieves an IdP config by ID.
// SECURITY: validates config belongs to the caller's tenant.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*TenantIdPConfig, error) {
	cfg, err := s.store.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("IdP config not found: %w", err)
	}
	if err := validateIdPTenant(ctx, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// List returns all IdP configs for a tenant.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID) ([]*TenantIdPConfig, error) {
	return s.store.ListByTenant(ctx, tenantID)
}

// Update modifies an existing IdP config.
func (s *Service) Update(ctx context.Context, id uuid.UUID, name, configJSON string, enabled bool) (*TenantIdPConfig, error) {
	cfg, err := s.store.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("IdP config not found: %w", err)
	}
	if err := validateIdPTenant(ctx, cfg); err != nil {
		return nil, err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, validationf("name is required")
	}
	if len(name) > 100 {
		return nil, validationf("name must be at most 100 characters")
	}
	if name != cfg.Name {
		// Mirror UNIQUE(tenant_id, name) for every store implementation.
		siblings, err := s.store.ListByTenant(ctx, cfg.TenantID)
		if err != nil {
			return nil, fmt.Errorf("failed to update: %w", err)
		}
		for _, c := range siblings {
			if c.ID != cfg.ID && c.Name == name {
				return nil, ErrDuplicate
			}
		}
	}

	cfg.Name = name
	cfg.ConfigJSON = configJSON
	cfg.Enabled = enabled
	cfg.UpdatedAt = time.Now()

	if err := s.store.Update(ctx, cfg); err != nil {
		return nil, fmt.Errorf("failed to update: %w", err)
	}
	return cfg, nil
}

// Delete removes an IdP config.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	cfg, err := s.store.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("IdP config not found: %w", err)
	}
	if err := validateIdPTenant(ctx, cfg); err != nil {
		return err
	}
	if err := s.store.Delete(ctx, id); err != nil {
		return fmt.Errorf("failed to delete: %w", err)
	}
	return nil
}

// validateIdPTenant ensures the config belongs to the caller's tenant.
// (#546 A3 R316) fail-closed: the old guard only checked tenancy when a
// tenant context was PRESENT (err == nil && TenantID != Nil) - a missing
// or Nil tenant ctx skipped the ownership check entirely and the bare-id
// update/delete proceeded (fail-open for direct-cluster calls that omit
// X-Tenant-ID). Mutations now require a real tenant context, matching the
// SQL-layer canon (role_repo.go WHERE id=$1 AND tenant_id=$2).
func validateIdPTenant(ctx context.Context, cfg *TenantIdPConfig) error {
	tc, err := ggidtenant.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return ErrTenantContext
	}
	if cfg.TenantID != tc.TenantID {
		return ErrForbidden
	}
	return nil
}

type MemoryStore struct {
	mu      sync.RWMutex
	configs map[uuid.UUID]*TenantIdPConfig
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{configs: make(map[uuid.UUID]*TenantIdPConfig)}
}

func (m *MemoryStore) Create(_ context.Context, c *TenantIdPConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configs[c.ID] = c
	return nil
}

func (m *MemoryStore) GetByID(_ context.Context, id uuid.UUID) (*TenantIdPConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.configs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return c, nil
}

func (m *MemoryStore) ListByTenant(_ context.Context, tenantID uuid.UUID) ([]*TenantIdPConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var result []*TenantIdPConfig
	for _, c := range m.configs {
		if c.TenantID == tenantID {
			result = append(result, c)
		}
	}
	return result, nil
}

func (m *MemoryStore) Update(_ context.Context, c *TenantIdPConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configs[c.ID] = c
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.configs[id]; !ok {
		return ErrNotFound
	}
	delete(m.configs, id)
	return nil
}
