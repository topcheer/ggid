package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// provisioningWebhookRepo persists provisioning webhooks in the
// webhook_endpoints table (migration 050 + 065). Mirrors the consent repo
// pattern (#53 batch-3 part-2): pool==nil guards everywhere, graceful
// EnsureSchema self-heal, tenant-scoped queries.
type provisioningWebhookRepo struct {
	pool *pgxpool.Pool
}

func newProvisioningWebhookRepo(pool *pgxpool.Pool) *provisioningWebhookRepo {
	return &provisioningWebhookRepo{pool: pool}
}

// EnsureSchema is non-fatal self-heal mirroring migration 065 (the migration
// remains the schema source of truth; this only closes drift on fresh envs).
func (r *provisioningWebhookRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		ALTER TABLE webhook_endpoints ADD COLUMN IF NOT EXISTS tenant_id UUID;
		CREATE INDEX IF NOT EXISTS idx_webhook_endpoints_tenant
			ON webhook_endpoints(tenant_id, created_at DESC);
	`)
	return err
}

// provisioningWebhookRecord is the persisted row shape. SecretHash is stored
// (SHA-256 hex) — the plaintext secret is returned exactly once by Create,
// mirroring the audit-webhooks precedent (#195 R76).
type provisioningWebhookRecord struct {
	ID         string
	TenantID   uuid.UUID
	URL        string
	Events     []string
	SecretHash string
	Enabled    bool
	CreatedAt  time.Time
}

// Create inserts a webhook; the returned plaintextSecret is handed back to
// the caller exactly once and never persisted in the clear.
func (r *provisioningWebhookRepo) Create(ctx context.Context, rec *provisioningWebhookRecord) (plaintextSecret string, err error) {
	if r.pool == nil {
		return "", nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	plaintextSecret = hex.EncodeToString(raw)
	h := sha256.Sum256([]byte(plaintextSecret))
	rec.SecretHash = hex.EncodeToString(h[:])
	if rec.ID == "" {
		rec.ID = uuid.New().String()
	}
	_, err = r.pool.Exec(ctx, `
		INSERT INTO webhook_endpoints (id, url, events, secret, tenant_id, enabled)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		rec.ID, rec.URL, rec.Events, rec.SecretHash, rec.TenantID, rec.Enabled)
	return plaintextSecret, err
}

// List returns tenant webhooks (never the secret hash), newest first,
// capped at 200 like every list surface.
func (r *provisioningWebhookRepo) List(ctx context.Context, tenantID uuid.UUID) ([]*provisioningWebhookRecord, error) {
	if r.pool == nil {
		return []*provisioningWebhookRecord{}, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, url, events, enabled, created_at
		FROM webhook_endpoints
		WHERE tenant_id = $1
		ORDER BY created_at DESC
		LIMIT 200`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*provisioningWebhookRecord{}
	for rows.Next() {
		rec := &provisioningWebhookRecord{TenantID: tenantID}
		if err := rows.Scan(&rec.ID, &rec.URL, &rec.Events, &rec.Enabled, &rec.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// SetProvisioningWebhookRepo wires the persisted webhook store.
func (h *HTTPHandler) SetProvisioningWebhookRepo(repo *provisioningWebhookRepo) {
	h.provisioningWebhookRepo = repo
}

// Delete removes a webhook scoped to the tenant; returns false when no row
// matched (tenant mismatch is indistinguishable from missing = 404).
func (r *provisioningWebhookRepo) Delete(ctx context.Context, id string, tenantID uuid.UUID) (bool, error) {
	if r.pool == nil {
		return false, nil
	}
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM webhook_endpoints WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
