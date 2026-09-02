package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TAPPolicy represents the tenant-wide Temporary Access Pass usage policy.
type TAPPolicy struct {
	TenantID      uuid.UUID `json:"tenant_id"`
	AllowedGroups []string  `json:"allowed_groups"`
	MaxPerDay     int       `json:"max_per_day"`
	TTLMinutes    int       `json:"ttl_minutes"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// TAPPolicyRepository manages TAP policy config in PostgreSQL.
type TAPPolicyRepository struct {
	pool *pgxpool.Pool
}

func NewTAPPolicyRepository(pool *pgxpool.Pool) *TAPPolicyRepository {
	return &TAPPolicyRepository{pool: pool}
}

func (r *TAPPolicyRepository) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS tap_policy (
			tenant_id      UUID PRIMARY KEY,
			allowed_groups TEXT[] NOT NULL DEFAULT '{}',
			max_per_day    INT NOT NULL DEFAULT 10,
			ttl_minutes   INT NOT NULL DEFAULT 15,
			updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
		);
	`)
	return err
}

// classifyPolicyScanError (#196 R77): only a genuinely absent row may fall
// back to the default policy (whose empty AllowedGroups means ALLOW-ALL).
// ANY other error (connection failure, timeout, schema drift) used to
// collapse into that default - one transient DB failure silently disabled
// the restrictive policy. Fail closed instead.
func classifyPolicyScanError(err error, tenantID uuid.UUID) (*TAPPolicy, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return &TAPPolicy{TenantID: tenantID, AllowedGroups: []string{}, MaxPerDay: 10, TTLMinutes: 15}, nil
	}
	return nil, err
}

func (r *TAPPolicyRepository) Get(ctx context.Context, tenantID uuid.UUID) (*TAPPolicy, error) {
	if r.pool == nil {
		return &TAPPolicy{TenantID: tenantID, AllowedGroups: []string{}, MaxPerDay: 10, TTLMinutes: 15}, nil
	}
	row := r.pool.QueryRow(ctx, `
		SELECT tenant_id, allowed_groups, max_per_day, ttl_minutes, updated_at
		FROM tap_policy WHERE tenant_id = $1`, tenantID)
	var p TAPPolicy
	err := row.Scan(&p.TenantID, &p.AllowedGroups, &p.MaxPerDay, &p.TTLMinutes, &p.UpdatedAt)
	if err != nil {
		return classifyPolicyScanError(err, tenantID)
	}
	return &p, nil
}

func (r *TAPPolicyRepository) Upsert(ctx context.Context, p *TAPPolicy) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO tap_policy (tenant_id, allowed_groups, max_per_day, ttl_minutes, updated_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (tenant_id) DO UPDATE SET
			allowed_groups = EXCLUDED.allowed_groups,
			max_per_day = EXCLUDED.max_per_day,
			ttl_minutes = EXCLUDED.ttl_minutes,
			updated_at = now()`,
		p.TenantID, p.AllowedGroups, p.MaxPerDay, p.TTLMinutes)
	return err
}

// IsGroupAllowed checks whether a group is permitted to use TAP.
// Empty allowed_groups = allow all groups. Infrastructure errors are
// returned to the caller (#196 R77) - the old `err != nil -> return true`
// fail-open let DB degradation disable the group restriction entirely.
func (r *TAPPolicyRepository) IsGroupAllowed(ctx context.Context, tenantID uuid.UUID, group string) (bool, error) {
	p, err := r.Get(ctx, tenantID)
	if err != nil {
		return false, err
	}
	if p == nil {
		return false, nil
	}
	if len(p.AllowedGroups) == 0 {
		return true, nil
	}
	for _, g := range p.AllowedGroups {
		if g == group {
			return true, nil
		}
	}
	return false, nil
}
