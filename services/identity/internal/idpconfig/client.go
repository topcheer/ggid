package idpconfig

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// App-level connectors. An OAuth client (an app) can own the settings of a
// social sign-in provider; a sign-in that names the app uses the app's entry
// for that provider instead of the tenant's (docs/design/social-connectors-
// per-app.md). The rows live in their own table (client_idp_configs,
// migration 085) so that nothing changes for a tenant's connectors or for an
// app that owns none.

// ErrClientNotFound is returned when the OAuth client does not exist in the
// tenant. The database reports it when an entry is written for such a client
// (the foreign key of client_idp_configs); the HTTP layer answers 404.
var ErrClientNotFound = errors.New("client not found in this tenant")

// providerSlugShape is what an app-level connector is named after: the
// provider's slug, in lower case (google, github, apple, ...).
var providerSlugShape = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)

// ClientIdPConfig is a social sign-in connector an OAuth client owns. Its
// config is the tenant connector's config (TenantIdPConfig.ConfigJSON): the
// secrets in it are sealed at rest by the store and never leave the service
// unmasked.
type ClientIdPConfig struct {
	ID         uuid.UUID
	TenantID   uuid.UUID
	ClientID   string // the app's OAuth client id (gcid_...)
	IdPType    IdPType
	Name       string // the provider slug, lower case
	ConfigJSON string
	Enabled    bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ClientStore is the persistence interface for app-level connectors.
type ClientStore interface {
	Create(ctx context.Context, config *ClientIdPConfig) error
	GetByID(ctx context.Context, id uuid.UUID) (*ClientIdPConfig, error)
	ListByClient(ctx context.Context, tenantID uuid.UUID, clientID string) ([]*ClientIdPConfig, error)
	Update(ctx context.Context, config *ClientIdPConfig) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// ClientService manages the connectors an app owns, with the same tenant
// ownership rule as the tenant's connectors: a change or a read by id is only
// allowed from the row's own tenant (validateClientTenant).
type ClientService struct {
	store ClientStore
}

// NewClientService creates the service of app-level connectors.
func NewClientService(store ClientStore) *ClientService {
	return &ClientService{store: store}
}

// Create adds a connector for an app. The name is the provider's slug; it is
// stored in lower case. Only oidc is accepted: an app's connector is a social
// sign-in provider, and nothing reads another protocol from this table.
func (s *ClientService) Create(ctx context.Context, tenantID uuid.UUID, clientID string, idpType IdPType, name, configJSON string) (*ClientIdPConfig, error) {
	if tenantID == uuid.Nil {
		return nil, validationf("tenant_id is required")
	}
	clientID, err := normalizeClientID(clientID)
	if err != nil {
		return nil, err
	}
	if idpType != IdPTypeOIDC {
		return nil, validationf("idp_type must be oidc: an app's connector is a social sign-in provider")
	}
	name, err = normalizeProviderSlug(name)
	if err != nil {
		return nil, err
	}
	// Mirror UNIQUE(tenant_id, client_id, name) for every store implementation.
	existing, err := s.store.ListByClient(ctx, tenantID, clientID)
	if err != nil {
		return nil, fmt.Errorf("failed to create the app's IdP config: %w", err)
	}
	for _, c := range existing {
		if c.Name == name {
			return nil, ErrDuplicate
		}
	}

	now := time.Now()
	cfg := &ClientIdPConfig{
		ID:         uuid.New(),
		TenantID:   tenantID,
		ClientID:   clientID,
		IdPType:    idpType,
		Name:       name,
		ConfigJSON: configJSON,
		Enabled:    true,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := s.store.Create(ctx, cfg); err != nil {
		if errors.Is(err, ErrClientNotFound) || errors.Is(err, ErrDuplicate) || errors.Is(err, ErrStoreUnavailable) {
			return nil, err
		}
		return nil, fmt.Errorf("failed to create the app's IdP config: %w", err)
	}
	return cfg, nil
}

// Get retrieves an app's connector by ID.
// SECURITY: validates the connector belongs to the caller's tenant.
func (s *ClientService) Get(ctx context.Context, id uuid.UUID) (*ClientIdPConfig, error) {
	cfg, err := s.store.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("IdP config not found: %w", err)
	}
	if err := validateClientTenant(ctx, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// List returns the connectors an app owns.
func (s *ClientService) List(ctx context.Context, tenantID uuid.UUID, clientID string) ([]*ClientIdPConfig, error) {
	return s.store.ListByClient(ctx, tenantID, clientID)
}

// Update modifies an app's connector. An empty name keeps the stored one
// (the HTTP layer fills it in before calling).
func (s *ClientService) Update(ctx context.Context, id uuid.UUID, name, configJSON string, enabled bool) (*ClientIdPConfig, error) {
	cfg, err := s.store.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("IdP config not found: %w", err)
	}
	if err := validateClientTenant(ctx, cfg); err != nil {
		return nil, err
	}
	name, err = normalizeProviderSlug(name)
	if err != nil {
		return nil, err
	}
	if name != cfg.Name {
		// Mirror UNIQUE(tenant_id, client_id, name) for every store implementation.
		siblings, err := s.store.ListByClient(ctx, cfg.TenantID, cfg.ClientID)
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

// Delete removes an app's connector. The app inherits the tenant's again.
func (s *ClientService) Delete(ctx context.Context, id uuid.UUID) error {
	cfg, err := s.store.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("IdP config not found: %w", err)
	}
	if err := validateClientTenant(ctx, cfg); err != nil {
		return err
	}
	if err := s.store.Delete(ctx, id); err != nil {
		return fmt.Errorf("failed to delete: %w", err)
	}
	return nil
}

// validateClientTenant ensures the connector belongs to the caller's tenant
// (the same fail-closed rule as validateIdPTenant: a missing tenant context
// is refused, not skipped).
func validateClientTenant(ctx context.Context, cfg *ClientIdPConfig) error {
	tc, err := ggidtenant.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return ErrTenantContext
	}
	if cfg.TenantID != tc.TenantID {
		return ErrForbidden
	}
	return nil
}

// normalizeClientID checks the app's identifier the way the sign-in bounds it:
// one line, no whitespace or "+", at most the 64 characters the column holds.
func normalizeClientID(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", validationf("client_id is required")
	}
	if len(v) > 64 || strings.ContainsAny(v, " \t\r\n+") || strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", validationf("client_id must be one line of at most 64 characters")
	}
	return v, nil
}

// normalizeProviderSlug lower-cases the provider's name and checks it has the
// shape the sign-in looks entries up by.
func normalizeProviderSlug(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", validationf("name is required")
	}
	if !providerSlugShape.MatchString(name) {
		return "", validationf("name must be the provider's slug: lower-case letters, digits, dots, dashes or underscores")
	}
	return name, nil
}

// ClientMemoryStore keeps app-level connectors in memory: unit tests and a
// dev instance without a database.
type ClientMemoryStore struct {
	mu      sync.RWMutex
	configs map[uuid.UUID]*ClientIdPConfig
}

// NewClientMemoryStore creates an in-memory store of app-level connectors.
func NewClientMemoryStore() *ClientMemoryStore {
	return &ClientMemoryStore{configs: make(map[uuid.UUID]*ClientIdPConfig)}
}

func (m *ClientMemoryStore) Create(_ context.Context, c *ClientIdPConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, other := range m.configs {
		if other.TenantID == c.TenantID && other.ClientID == c.ClientID && other.Name == c.Name {
			return ErrDuplicate
		}
	}
	m.configs[c.ID] = c
	return nil
}

func (m *ClientMemoryStore) GetByID(_ context.Context, id uuid.UUID) (*ClientIdPConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.configs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return c, nil
}

func (m *ClientMemoryStore) ListByClient(_ context.Context, tenantID uuid.UUID, clientID string) ([]*ClientIdPConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var result []*ClientIdPConfig
	for _, c := range m.configs {
		if c.TenantID == tenantID && c.ClientID == clientID {
			result = append(result, c)
		}
	}
	return result, nil
}

func (m *ClientMemoryStore) Update(_ context.Context, c *ClientIdPConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.configs[c.ID]; !ok {
		return ErrNotFound
	}
	m.configs[c.ID] = c
	return nil
}

func (m *ClientMemoryStore) Delete(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.configs[id]; !ok {
		return ErrNotFound
	}
	delete(m.configs, id)
	return nil
}

// ClientPGStore persists app-level connectors in client_idp_configs
// (migration 085). Secrets are sealed exactly as the tenant's are.
type ClientPGStore struct {
	pool *pgxpool.Pool
}

// NewClientPGStore wraps a pgx pool. A nil pool yields a store that fails
// closed with ErrStoreUnavailable.
func NewClientPGStore(pool *pgxpool.Pool) *ClientPGStore {
	return &ClientPGStore{pool: pool}
}

const clientIdPConfigColumns = `id, tenant_id, client_id, idp_type, name,
	config_json::text AS config_json,
	enabled,
	created_at,
	updated_at`

func (s *ClientPGStore) Create(ctx context.Context, c *ClientIdPConfig) error {
	if s.pool == nil {
		return ErrStoreUnavailable
	}
	sealed, err := SealConfigJSON(c.ConfigJSON)
	if err != nil {
		return err
	}
	if c.ID == uuid.Nil {
		c.ID = uuid.New()
	}
	now := time.Now()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	c.ConfigJSON = sealed

	_, err = s.pool.Exec(ctx, `
		INSERT INTO client_idp_configs
			(id, tenant_id, client_id, idp_type, name, config_json, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9)`,
		c.ID, c.TenantID, c.ClientID, string(c.IdPType), c.Name, sealed, c.Enabled, c.CreatedAt, c.UpdatedAt)
	if err != nil {
		switch {
		case isUniqueViolation(err):
			return ErrDuplicate
		case isForeignKeyViolation(err):
			return ErrClientNotFound
		}
		return fmt.Errorf("insert client_idp_configs: %w", err)
	}
	return nil
}

func (s *ClientPGStore) GetByID(ctx context.Context, id uuid.UUID) (*ClientIdPConfig, error) {
	if s.pool == nil {
		return nil, ErrStoreUnavailable
	}
	row := s.pool.QueryRow(ctx, `SELECT `+clientIdPConfigColumns+` FROM client_idp_configs WHERE id = $1`, id)
	c, err := scanClientConfig(row)
	if err != nil {
		return nil, translateReadErr(err)
	}
	return c, nil
}

func (s *ClientPGStore) ListByClient(ctx context.Context, tenantID uuid.UUID, clientID string) ([]*ClientIdPConfig, error) {
	if s.pool == nil {
		return nil, ErrStoreUnavailable
	}
	rows, err := s.pool.Query(ctx, `SELECT `+clientIdPConfigColumns+`
		FROM client_idp_configs WHERE tenant_id = $1 AND client_id = $2 ORDER BY created_at, name`, tenantID, clientID)
	if err != nil {
		return nil, fmt.Errorf("query client_idp_configs: %w", err)
	}
	defer rows.Close()
	var result []*ClientIdPConfig
	for rows.Next() {
		c, err := scanClientConfig(rows)
		if err != nil {
			return nil, translateReadErr(err)
		}
		result = append(result, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate client_idp_configs: %w", err)
	}
	return result, nil
}

// Update writes name, config and the switch. The row's tenant and client are
// part of the condition: an update never moves a connector to another app.
func (s *ClientPGStore) Update(ctx context.Context, c *ClientIdPConfig) error {
	if s.pool == nil {
		return ErrStoreUnavailable
	}
	sealed, err := SealConfigJSON(c.ConfigJSON)
	if err != nil {
		return err
	}
	c.UpdatedAt = time.Now()
	c.ConfigJSON = sealed

	tag, err := s.pool.Exec(ctx, `
		UPDATE client_idp_configs
		SET idp_type = $4, name = $5, config_json = $6::jsonb, enabled = $7, updated_at = $8
		WHERE id = $1 AND tenant_id = $2 AND client_id = $3`,
		c.ID, c.TenantID, c.ClientID, string(c.IdPType), c.Name, sealed, c.Enabled, c.UpdatedAt)
	if err != nil {
		switch {
		case isUniqueViolation(err):
			return ErrDuplicate
		case isForeignKeyViolation(err):
			return ErrClientNotFound
		}
		return fmt.Errorf("update client_idp_configs: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *ClientPGStore) Delete(ctx context.Context, id uuid.UUID) error {
	if s.pool == nil {
		return ErrStoreUnavailable
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM client_idp_configs WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete client_idp_configs: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func scanClientConfig(row rowScanner) (*ClientIdPConfig, error) {
	var c ClientIdPConfig
	var idpType string
	if err := row.Scan(&c.ID, &c.TenantID, &c.ClientID, &idpType, &c.Name, &c.ConfigJSON, &c.Enabled, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.IdPType = IdPType(idpType)
	return &c, nil
}

// isForeignKeyViolation reports a refused reference: here, an entry for an
// OAuth client that does not exist in the tenant.
func isForeignKeyViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23503"
}
