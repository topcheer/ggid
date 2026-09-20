package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CampaignRepo is a DB-backed campaign store replacing the in-memory map.
type CampaignRepo struct {
	pool *pgxpool.Pool
}

func NewCampaignRepo(pool *pgxpool.Pool) *CampaignRepo {
	return &CampaignRepo{pool: pool}
}

func (r *CampaignRepo) Create(ctx context.Context, c *ReviewCampaign) error {
	// (#958 R59) validation holds regardless of pool: garbage reviewer
	// strings previously degraded to uuid.Nil silently.
	reviewerID, err := uuid.Parse(c.ReviewerID)
	if err != nil {
		return fmt.Errorf("invalid reviewer_id: %w", err)
	}
	if r.pool == nil {
		return nil
	}
	var deadline interface{}
	if !c.Deadline.IsZero() {
		deadline = c.Deadline
	}
	return r.pool.QueryRow(ctx, `
		INSERT INTO iga_campaigns (tenant_id, scope, scope_id, reviewer_id, deadline, status)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at
	`, c.TenantID, c.Scope, c.ScopeID, reviewerID, deadline, c.Status,
	).Scan(&c.ID, &c.CreatedAt)
}

func (r *CampaignRepo) ListActive(ctx context.Context, tenantID string) ([]*ReviewCampaign, error) {
	// (#958 R59) empty/garbage tenant no longer folds to uuid.Nil
	// (callers used to pass "" and match the wrong - or every - row).
	tid, perr := uuid.Parse(tenantID)
	if perr != nil {
		return nil, fmt.Errorf("invalid tenant id: %w", perr)
	}
	if r.pool == nil {
		return []*ReviewCampaign{}, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, tenant_id, scope, scope_id, reviewer_id, deadline, status, decision, notes, created_at, submitted_at
		FROM iga_campaigns WHERE tenant_id = $1 AND status = 'active' ORDER BY created_at DESC
	`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanCampaigns(rows)
}

func (r *CampaignRepo) GetByID(ctx context.Context, id, tenantID string) (*ReviewCampaign, error) {
	if r.pool == nil {
		return nil, nil
	}
	// (#958 R59 continuation) garbage no longer folds to uuid.Nil (which
	// silently matched nothing - honest error instead).
	cid, perr := uuid.Parse(id)
	if perr != nil {
		return nil, fmt.Errorf("invalid campaign id: %w", perr)
	}
	tid, terr := uuid.Parse(tenantID)
	if terr != nil {
		return nil, fmt.Errorf("invalid tenant id: %w", terr)
	}
	row := r.pool.QueryRow(ctx, `
		SELECT id, tenant_id, scope, scope_id, reviewer_id, deadline, status, decision, notes, created_at, submitted_at
		FROM iga_campaigns WHERE id = $1 AND tenant_id = $2
	`, cid, tid)
	return scanCampaignRow(row)
}

// ErrCampaignNotActive is returned by Submit when the conditional UPDATE
// matched 0 rows (#564 R321): the campaign was completed concurrently
// between the handler's Get and Submit - the caller must NOT fake a
// completed 200 or run revoke side effects on the stale struct.
var ErrCampaignNotActive = errors.New("campaign not active")

func (r *CampaignRepo) Submit(ctx context.Context, id, tenantID, decision, notes string) error {
	if r.pool == nil {
		// (#564 R321) a zero-persistence no-op reported as success is a
		// lie the handler used to convert into a fake completed 200.
		return errors.New("campaign store unavailable")
	}
	// (#958 R59 continuation) garbage no longer folds to uuid.Nil.
	cid, perr := uuid.Parse(id)
	if perr != nil {
		return fmt.Errorf("invalid campaign id: %w", perr)
	}
	tid, terr := uuid.Parse(tenantID)
	if terr != nil {
		return fmt.Errorf("invalid tenant id: %w", terr)
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE iga_campaigns SET status = 'completed', decision = $3, notes = $4, submitted_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 'active'
	`, cid, tid, decision, notes)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCampaignNotActive
	}
	return nil
}

// --- Helpers ---

func scanCampaigns(rows pgx.Rows) ([]*ReviewCampaign, error) {
	var result []*ReviewCampaign
	for rows.Next() {
		c, err := scanCampaignRow(rows)
		if err != nil {
			// (#824 R47) silent row drop truncated the campaign list with a
			// 200 - log the loss so truncation is observable.
			slog.Warn("scanCampaigns: row dropped", "error", err)
			continue
		}
		result = append(result, c)
	}
	// (#824 R47) mid-iteration failures must not masquerade as a complete list.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func scanCampaignRow(row interface {
	Scan(dest ...any) error
}) (*ReviewCampaign, error) {
	var (
		c           ReviewCampaign
		reviewerID  *uuid.UUID
		decision    *string
		notes       *string
		submittedAt *time.Time
		rawDetail   []byte
	)
	_ = rawDetail
	err := row.Scan(
		&c.ID, &c.TenantID, &c.Scope, &c.ScopeID, &reviewerID, &c.Deadline,
		&c.Status, &decision, &notes, &c.CreatedAt, &submittedAt,
	)
	if err != nil {
		return nil, err
	}
	if reviewerID != nil {
		c.ReviewerID = reviewerID.String()
	}
	if decision != nil {
		c.Decision = *decision
	}
	if notes != nil {
		c.Notes = *notes
	}
	c.SubmittedAt = submittedAt
	return &c, nil
}

// Ensure json import is used.
var _ = json.Marshal

// CampaignItem represents a single user's review within a campaign.
type CampaignItem struct {
	ID         string     `json:"id"`
	CampaignID string     `json:"campaign_id"`
	UserID     string     `json:"user_id"`
	RoleID     string     `json:"role_id"`
	Decision   string     `json:"decision"`
	DecidedAt  *time.Time `json:"decided_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// ListRevokeItems returns campaign items with decision=revoke for a campaign.
func (r *CampaignRepo) ListRevokeItems(ctx context.Context, campaignID string) ([]*CampaignItem, error) {
	if r.pool == nil {
		return []*CampaignItem{}, nil
	}
	cid, err := uuid.Parse(campaignID)
	if err != nil {
		return nil, fmt.Errorf("invalid campaign_id: %w", err)
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, campaign_id::text, user_id::text, role_id::text, decision, decided_at, created_at
		FROM iga_campaign_items WHERE campaign_id = $1 AND decision = 'revoke'
	`, cid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []*CampaignItem
	for rows.Next() {
		var item CampaignItem
		var decidedAt *time.Time
		if err := rows.Scan(&item.ID, &item.CampaignID, &item.UserID, &item.RoleID, &item.Decision, &decidedAt, &item.CreatedAt); err != nil {
			// (#879 R73) a skipped row silently drops a revoke decision.
			return nil, err
		}
		item.DecidedAt = decidedAt
		items = append(items, &item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// ListItems returns items for a campaign (regardless of decision), capped at
// 2000 rows (#572 R326). The caller tenant is a bound parameter in the EXISTS
// clause - the #56 R28 tautology note is resolved here.
func (r *CampaignRepo) ListItems(ctx context.Context, campaignID string, tenantID uuid.UUID) ([]*CampaignItem, error) {
	if r.pool == nil {
		return []*CampaignItem{}, nil
	}
	cid, err := uuid.Parse(campaignID)
	if err != nil {
		return nil, fmt.Errorf("invalid campaign_id: %w", err)
	}
	// (#572 R326) the old EXISTS compared c.tenant_id to a subquery on the
	// same campaign row (tautology) and had no LIMIT; caller tenant is now a
	// bound parameter and the result is capped.
	rows, err := r.pool.Query(ctx, `
		SELECT ci.id, ci.campaign_id::text, ci.user_id::text, ci.role_id::text, ci.decision, ci.decided_at, ci.created_at
		FROM iga_campaign_items ci
		WHERE ci.campaign_id = $1
		AND EXISTS (SELECT 1 FROM iga_campaigns c WHERE c.id = ci.campaign_id AND c.tenant_id = $2)
		ORDER BY ci.created_at DESC
		LIMIT 2000
	`, cid, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []*CampaignItem
	for rows.Next() {
		var item CampaignItem
		var decidedAt *time.Time
		if err := rows.Scan(&item.ID, &item.CampaignID, &item.UserID, &item.RoleID, &item.Decision, &decidedAt, &item.CreatedAt); err != nil {
			// (#879 R73) same as ListRevokeItems: surface, don't truncate.
			return nil, err
		}
		item.DecidedAt = decidedAt
		items = append(items, &item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// AddItem adds a review item to a campaign.
// SECURITY: Only allow adding to a campaign that belongs to the same tenant.
func (r *CampaignRepo) AddItem(ctx context.Context, item *CampaignItem, tenantID string) error {
	if r.pool == nil {
		return nil
	}
	cid, err := uuid.Parse(item.CampaignID)
	if err != nil {
		return fmt.Errorf("invalid campaign_id: %w", err)
	}
	uid, err := uuid.Parse(item.UserID)
	if err != nil {
		return fmt.Errorf("invalid user_id: %w", err)
	}
	rid, err := uuid.Parse(item.RoleID)
	if err != nil {
		return fmt.Errorf("invalid role_id: %w", err)
	}
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		return fmt.Errorf("invalid tenant_id: %w", err)
	}
	return r.pool.QueryRow(ctx, `
		INSERT INTO iga_campaign_items (campaign_id, user_id, role_id, decision)
		SELECT $1, $2, $3, COALESCE($4, 'pending')
		WHERE EXISTS (SELECT 1 FROM iga_campaigns WHERE id = $1 AND tenant_id = $5)
		RETURNING id, created_at
	`, cid, uid, rid, item.Decision, tid).Scan(&item.ID, &item.CreatedAt)
}
