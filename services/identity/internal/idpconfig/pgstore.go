package idpconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Errors surfaced by the store / service. Handlers map these to HTTP codes.
var (
	// ErrNotFound is returned when no config matches the requested id.
	ErrNotFound = errors.New("IdP config not found")
	// ErrForbidden is returned when the config exists but belongs to another
	// tenant. The message deliberately matches ErrNotFound so the HTTP layer
	// can answer 404 without leaking the existence of a foreign resource.
	ErrForbidden = errors.New("IdP config not found")
	// ErrDuplicate is returned when the tenant already has a config with the
	// same name (UNIQUE(tenant_id, name)).
	ErrDuplicate = errors.New("IdP config with this name already exists for the tenant")
	// ErrStoreUnavailable is returned when no database is configured.
	ErrStoreUnavailable = errors.New("IdP config store unavailable: database not configured")
)

// sealedPrefix marks a config value that is encrypted at rest.
const sealedPrefix = "enc:"

// secretKeys are the config_json fields sealed at rest (AES-256-GCM from
// pkg/crypto). The auth-service reader (loadSocialConfig) unwraps the prefix
// at login time, so sealing is transparent to every consumer.
var secretKeys = []string{"client_secret", "private_key", "sp_private_key", "bind_password", "password", "secret"}

// SealConfigJSON encrypts every secret field of a config_json object.
//
//   - Values already sealed ("enc:" prefix) are left untouched, so an update
//     that echoes back a stored value never double-encrypts.
//   - Input that is not a JSON object passes through unchanged (nothing to seal).
//   - A missing GGID_ENCRYPTION_KEY is a hard error (fail-closed): secrets are
//     never persisted in plaintext outside dev/test.
func SealConfigJSON(configJSON string) (string, error) {
	return sealConfigJSON(configJSON, ggidcrypto.EncryptTOTPSecret)
}

// UnsealConfigJSON reverses SealConfigJSON. Legacy plaintext values (no
// prefix) are returned as-is by pkg/crypto's decryptor in dev/test only.
func UnsealConfigJSON(configJSON string) (string, error) {
	return unsealConfigJSON(configJSON, ggidcrypto.DecryptTOTPSecret)
}

// HasSealedSecrets reports whether any secret field of the object is sealed.
func HasSealedSecrets(configJSON string) bool {
	m, ok := parseObject(configJSON)
	if !ok {
		return false
	}
	for _, k := range secretKeys {
		if v, ok := m[k].(string); ok && strings.HasPrefix(v, sealedPrefix) {
			return true
		}
	}
	return false
}

// MaskSecrets strips every secret field from a config_json object so it can be
// returned to an API client. It returns the redacted JSON and the names of the
// secret fields that carry a (non-empty) value - "configured" indicators only,
// never the values themselves. Sealed ("enc:") and legacy plaintext values are
// both removed. Input that is not a JSON object is returned unchanged with no
// secret names (there is nothing to strip).
func MaskSecrets(configJSON string) (masked string, secretNames []string, err error) {
	m, ok := parseObject(configJSON)
	if !ok {
		return configJSON, nil, nil
	}
	for _, k := range secretKeys {
		if v, ok := m[k].(string); ok && v != "" {
			secretNames = append(secretNames, k)
		}
		delete(m, k)
	}
	out, err := marshalObject(m)
	if err != nil {
		return "", nil, err
	}
	return out, secretNames, nil
}

func sealConfigJSON(configJSON string, seal func(string) (string, error)) (string, error) {
	m, ok := parseObject(configJSON)
	if !ok {
		if strings.TrimSpace(configJSON) == "" {
			return "{}", nil
		}
		return configJSON, nil
	}
	changed := false
	for _, k := range secretKeys {
		v, ok := m[k].(string)
		if !ok || v == "" || strings.HasPrefix(v, sealedPrefix) {
			continue
		}
		sealed, err := seal(v)
		if err != nil {
			return "", fmt.Errorf("seal %s: %w", k, err)
		}
		m[k] = sealed
		changed = true
	}
	if !changed {
		return configJSON, nil
	}
	return marshalObject(m)
}

func unsealConfigJSON(configJSON string, unseal func(string) (string, error)) (string, error) {
	m, ok := parseObject(configJSON)
	if !ok {
		return configJSON, nil
	}
	changed := false
	for _, k := range secretKeys {
		v, ok := m[k].(string)
		if !ok || !strings.HasPrefix(v, sealedPrefix) {
			continue
		}
		plain, err := unseal(v)
		if err != nil {
			return "", fmt.Errorf("unseal %s: %w", k, err)
		}
		m[k] = plain
		changed = true
	}
	if !changed {
		return configJSON, nil
	}
	return marshalObject(m)
}

// parseObject decodes a JSON object. Numbers are kept verbatim (UseNumber) so
// re-marshalling never alters integer values.
func parseObject(configJSON string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(configJSON)
	if trimmed == "" {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, false
	}
	return m, true
}

func marshalObject(m map[string]any) (string, error) {
	out, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("marshal config: %w", err)
	}
	return string(out), nil
}

// PGStore persists IdP configs in tenant_idp_configs (migration 078).
//
// The row keeps the full protocol config in config_json (secret fields sealed)
// and additionally flattens client_id / client_secret / scopes into dedicated
// columns so the auth-service reader and SQL tooling can query them directly.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore wraps a pgx pool. A nil pool yields a store that fails closed with
// ErrStoreUnavailable (use NewMemoryStore for tests / dev without a database).
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

const idpConfigColumns = `id, tenant_id, idp_type, name,
	COALESCE(config_json::text, '{}') AS config_json,
	COALESCE(enabled, true) AS enabled,
	COALESCE(created_at, now()) AS created_at,
	COALESCE(updated_at, now()) AS updated_at`

func (s *PGStore) Create(ctx context.Context, c *TenantIdPConfig) error {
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
	f := flatten(sealed)
	c.ConfigJSON = sealed

	_, err = s.pool.Exec(ctx, `
		INSERT INTO tenant_idp_configs
			(id, tenant_id, idp_type, name, provider, client_id, client_secret, config_json, scopes, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12)`,
		c.ID, c.TenantID, string(c.IdPType), c.Name, c.Name, f.clientID, f.clientSecret, sealed, f.scopes, c.Enabled, c.CreatedAt, c.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrDuplicate
		}
		return fmt.Errorf("insert tenant_idp_configs: %w", err)
	}
	return nil
}

func (s *PGStore) GetByID(ctx context.Context, id uuid.UUID) (*TenantIdPConfig, error) {
	if s.pool == nil {
		return nil, ErrStoreUnavailable
	}
	row := s.pool.QueryRow(ctx, `SELECT `+idpConfigColumns+` FROM tenant_idp_configs WHERE id = $1`, id)
	c, err := scanConfig(row)
	if err != nil {
		return nil, translateReadErr(err)
	}
	return c, nil
}

func (s *PGStore) ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]*TenantIdPConfig, error) {
	if s.pool == nil {
		return nil, ErrStoreUnavailable
	}
	rows, err := s.pool.Query(ctx, `SELECT `+idpConfigColumns+`
		FROM tenant_idp_configs WHERE tenant_id = $1 ORDER BY created_at, name`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("query tenant_idp_configs: %w", err)
	}
	defer rows.Close()
	var result []*TenantIdPConfig
	for rows.Next() {
		c, err := scanConfig(rows)
		if err != nil {
			return nil, translateReadErr(err)
		}
		result = append(result, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tenant_idp_configs: %w", err)
	}
	return result, nil
}

func (s *PGStore) Update(ctx context.Context, c *TenantIdPConfig) error {
	if s.pool == nil {
		return ErrStoreUnavailable
	}
	sealed, err := SealConfigJSON(c.ConfigJSON)
	if err != nil {
		return err
	}
	c.UpdatedAt = time.Now()
	f := flatten(sealed)
	c.ConfigJSON = sealed

	tag, err := s.pool.Exec(ctx, `
		UPDATE tenant_idp_configs
		SET idp_type = $3, name = $4, provider = $5, client_id = $6, client_secret = $7,
		    config_json = $8::jsonb, scopes = $9, enabled = $10, updated_at = $11
		WHERE id = $1 AND tenant_id = $2`,
		c.ID, c.TenantID, string(c.IdPType), c.Name, c.Name, f.clientID, f.clientSecret, sealed, f.scopes, c.Enabled, c.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrDuplicate
		}
		return fmt.Errorf("update tenant_idp_configs: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) Delete(ctx context.Context, id uuid.UUID) error {
	if s.pool == nil {
		return ErrStoreUnavailable
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM tenant_idp_configs WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete tenant_idp_configs: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// rowScanner is the subset of pgx.Row / pgx.Rows used by scanConfig.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanConfig(row rowScanner) (*TenantIdPConfig, error) {
	var c TenantIdPConfig
	var idpType string
	if err := row.Scan(&c.ID, &c.TenantID, &idpType, &c.Name, &c.ConfigJSON, &c.Enabled, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.IdPType = IdPType(idpType)
	return &c, nil
}

// flattened holds the dedicated column values extracted from the sealed config.
type flattened struct {
	clientID     string
	clientSecret string // sealed
	scopes       []string
}

func flatten(sealedJSON string) flattened {
	var f flattened
	m, ok := parseObject(sealedJSON)
	if !ok {
		return f
	}
	if v, ok := m["client_id"].(string); ok {
		f.clientID = v
	}
	if v, ok := m["client_secret"].(string); ok {
		f.clientSecret = v
	}
	if raw, ok := m["scopes"].([]any); ok {
		for _, item := range raw {
			if s, ok := item.(string); ok && s != "" {
				f.scopes = append(f.scopes, s)
			}
		}
	}
	return f
}

func isUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

func translateReadErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
