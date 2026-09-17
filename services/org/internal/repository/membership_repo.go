package repository

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MembershipRepository manages membership persistence.
type MembershipRepository struct {
	db *pgxpool.Pool
}

func NewMembershipRepository(db *pgxpool.Pool) *MembershipRepository {
	return &MembershipRepository{db: db}
}

// UserExistsForTenant (#790 R34) target-user validation: a membership
// writes (tenant_id, user_id) verbatim from the caller's org context - the
// user UUID is client-supplied on all four invite paths (single add, bulk,
// CSV, gRPC) and memberships.user_id has NO FK (001_all_up.sql:77), so an
// org-admin could bind ANOTHER tenant's user as a ghost member.
// CountByOrg (#816 R44): stats paged the full membership list to count in
// Go; one indexed COUNT replaces the page loop.
func (r *MembershipRepository) CountByOrg(ctx context.Context, tenantID, orgID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM memberships WHERE tenant_id = $1 AND org_id = $2`,
		tenantID, orgID).Scan(&n)
	return n, err
}

func (r *MembershipRepository) UserExistsForTenant(ctx context.Context, userID, tenantID uuid.UUID) (bool, error) {
	var one int
	err := r.db.QueryRow(ctx,
		`SELECT 1 FROM users WHERE id = $1 AND tenant_id = $2`, userID, tenantID).Scan(&one)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Create inserts a new membership (invitation).
func (r *MembershipRepository) Create(ctx context.Context, m *domain.Membership) error {
	metaJSON, _ := json.Marshal(m.Metadata)
	// (#849 R57) ON CONFLICT DO NOTHING against uq_memberships_live_scope
	// (deploy 073 / org 000003): the pre-check in the service is advisory;
	// the DB is the final arbiter so concurrent invites cannot both land.
	query := `
		INSERT INTO memberships (user_id, tenant_id, org_id, dept_id, team_id, title, status, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT DO NOTHING
		RETURNING id, created_at`
	status := m.Status
	if status == "" {
		status = domain.MembershipInvited
	}
	err := r.db.QueryRow(ctx, query,
		m.UserID, m.TenantID, m.OrgID, m.DeptID, m.TeamID, m.Title, status, metaJSON,
	).Scan(&m.ID, &m.JoinedAt)
	if stderrors.Is(err, pgx.ErrNoRows) {
		// Conflict target hit (bare DO NOTHING returns no row): the scope
		// already holds an invited/active membership.
		return errors.AlreadyExists("membership", m.UserID.String())
	}
	return err
}

// ExistsForScope reports whether the user already holds an invited or
// active membership for the same scope (#64 R31 invite dedup).
func (r *MembershipRepository) ExistsForScope(ctx context.Context, m *domain.Membership) (bool, error) {
	var exists bool
	err := r.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM memberships
		  WHERE user_id = $1 AND tenant_id = $2
		    AND org_id IS NOT DISTINCT FROM $3
		    AND dept_id IS NOT DISTINCT FROM $4
		    AND team_id IS NOT DISTINCT FROM $5
		    AND status IN ('invited','active'))`,
		m.UserID, m.TenantID, m.OrgID, m.DeptID, m.TeamID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check membership exists: %w", err)
	}
	return exists, nil
}

// Activate sets a membership status to active and records join time.
// (#573 E1 R328 batch-2) caller/row tenant as bound parameter (was a
// same-row tautological subquery, #56 family).
func (r *MembershipRepository) Activate(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	// (#64 R31) Previously RowsAffected was discarded: activating an
	// already-removed/unknown membership silently "succeeded".
	cmd, err := r.db.Exec(ctx,
		`UPDATE memberships SET status = 'active', joined_at = $2 WHERE id = $1 AND status = 'invited' AND tenant_id = $3`,
		id, time.Now(), tenantID)
	if err != nil {
		return fmt.Errorf("activate membership: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return errors.NotFound("membership", id.String())
	}
	return nil
}

// Remove sets a membership status to removed.
// (#573 E1 R328 batch-2) caller tenant as strict bound parameter.
func (r *MembershipRepository) Remove(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	// (#64 R31) Same RowsAffected honesty as Activate.
	cmd, err := r.db.Exec(ctx, `UPDATE memberships SET status = 'removed' WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		return fmt.Errorf("remove membership: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return errors.NotFound("membership", id.String())
	}
	return nil
}

// RemoveByIDs batch-removes memberships in a single round-trip.
// (#482(B) R273) the bulk org-member-remove handler previously issued one
// Remove per member - up to ~1000 serial UPDATE round-trips per admin
// request (bounded by the List cap). RowsAffected mirrors the summed
// per-member semantics (already-removed ids count as 0).
func (r *MembershipRepository) RemoveByIDs(ctx context.Context, ids []uuid.UUID, tenantID uuid.UUID) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	// (#572 R327) the old guard `tenant_id = ANY(SELECT tenant_id FROM
	// memberships WHERE id = ANY($1))` compared the rows' own tenants to
	// themselves (tautology - #56 R28 family); the caller tenant is now a
	// bound parameter. Nil tenant matches nothing (fail-closed).
	cmd, err := r.db.Exec(ctx,
		`UPDATE memberships SET status = 'removed' WHERE id = ANY($1) AND tenant_id = $2`,
		ids, tenantID)
	if err != nil {
		return 0, fmt.Errorf("remove memberships batch: %w", err)
	}
	return cmd.RowsAffected(), nil
}

// MatchMemberUserIDs (#835 R55) returns the subset of userIDs holding a
// membership row in the org (tenant+org scoped) in ONE round-trip. Replaces
// the bulk-remove handler's List-page matching, which silently no-opped
// every member past the service pageSize clamp and the #835 >1000 truncation.
func (r *MembershipRepository) MatchMemberUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) ([]uuid.UUID, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	rows, err := r.db.Query(ctx,
		`SELECT DISTINCT user_id FROM memberships WHERE tenant_id = $1 AND org_id = $2 AND user_id = ANY($3)`,
		tenantID, orgID, userIDs)
	if err != nil {
		return nil, fmt.Errorf("match member user ids: %w", err)
	}
	defer rows.Close()
	matched := make([]uuid.UUID, 0, len(userIDs))
	for rows.Next() {
		var uid uuid.UUID
		if err := rows.Scan(&uid); err != nil {
			return nil, fmt.Errorf("scan member user id: %w", err)
		}
		matched = append(matched, uid)
	}
	return matched, rows.Err()
}

// RemoveByOrgUserIDs (#835 R55) soft-removes every membership of the given
// users in one org (tenant scoped), single round-trip. RowsAffected mirrors
// SQL semantics: already-removed rows still count (values re-written).
func (r *MembershipRepository) RemoveByOrgUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) (int64, error) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	cmd, err := r.db.Exec(ctx,
		`UPDATE memberships SET status = 'removed' WHERE tenant_id = $1 AND org_id = $2 AND user_id = ANY($3)`,
		tenantID, orgID, userIDs)
	if err != nil {
		return 0, fmt.Errorf("remove memberships by org user ids: %w", err)
	}
	return cmd.RowsAffected(), nil
}

// GetByID retrieves a membership by ID.
// NOTE (#56 R28): the self-referencing tenant_id subquery below is a tautology (it compares the row's own tenant_id to itself) and provides NO tenant isolation by itself. Cross-tenant protection is enforced at the handler layer via validateObjectTenant; SQL-level hardening (caller tenant as bind param) is tracked in #56.
// (#573 E1 R328 batch-2) tautology -> bound parameter. Non-nil caller
// tenant pins the read; nil = pre-guard validation load (gRPC legacy mode).
func (r *MembershipRepository) GetByID(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Membership, error) {
	m := &domain.Membership{}
	var metaBytes []byte
	query := `SELECT id, user_id, tenant_id, org_id, dept_id, team_id, title, status, joined_at, metadata FROM memberships WHERE id = $1 AND ($2::uuid IS NULL OR tenant_id = $2::uuid)`
	err := r.db.QueryRow(ctx, query, id, tenantID).Scan(
		&m.ID, &m.UserID, &m.TenantID, &m.OrgID, &m.DeptID, &m.TeamID, &m.Title, &m.Status, &m.JoinedAt, &metaBytes,
	)
	if err != nil {
		return nil, mapErr(err, "membership", id.String())
	}
	if len(metaBytes) > 0 {
		json.Unmarshal(metaBytes, &m.Metadata)
	}
	return m, nil
}

// ListMembersFilter holds parameters for querying memberships.
type ListMembersFilter struct {
	TenantID uuid.UUID
	OrgID    *uuid.UUID
	DeptID   *uuid.UUID
	TeamID   *uuid.UUID
	Status   domain.MembershipStatus
}

// List returns memberships matching the filter with pagination.
func (r *MembershipRepository) List(ctx context.Context, filter ListMembersFilter, limit, offset int) ([]*domain.Membership, error) {
	query := `SELECT id, user_id, tenant_id, org_id, dept_id, team_id, title, status, joined_at, metadata FROM memberships WHERE tenant_id = $1`
	args := []any{filter.TenantID}
	n := 2

	if filter.OrgID != nil {
		query += fmt.Sprintf(` AND org_id = $%d`, n)
		args = append(args, *filter.OrgID)
		n++
	}
	if filter.DeptID != nil {
		query += fmt.Sprintf(` AND dept_id = $%d`, n)
		args = append(args, *filter.DeptID)
		n++
	}
	if filter.TeamID != nil {
		query += fmt.Sprintf(` AND team_id = $%d`, n)
		args = append(args, *filter.TeamID)
		n++
	}
	if filter.Status != "" {
		query += fmt.Sprintf(` AND status = $%d`, n)
		args = append(args, filter.Status)
		n++
	}

	query += fmt.Sprintf(` ORDER BY joined_at DESC NULLS LAST, id DESC LIMIT $%d OFFSET $%d`, n, n+1)
	args = append(args, limit, offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list memberships: %w", err)
	}
	defer rows.Close()

	var memberships []*domain.Membership
	for rows.Next() {
		m := &domain.Membership{}
		var metaBytes []byte
		if err := rows.Scan(&m.ID, &m.UserID, &m.TenantID, &m.OrgID, &m.DeptID, &m.TeamID, &m.Title, &m.Status, &m.JoinedAt, &metaBytes); err != nil {
			return nil, err
		}
		if len(metaBytes) > 0 {
			json.Unmarshal(metaBytes, &m.Metadata)
		}
		memberships = append(memberships, m)
	}
	return memberships, rows.Err()
}
