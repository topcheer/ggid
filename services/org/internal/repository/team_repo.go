package repository

import (
	"context"
	"fmt"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TeamRepository manages team persistence.
type TeamRepository struct {
	db *pgxpool.Pool
}

func NewTeamRepository(db *pgxpool.Pool) *TeamRepository {
	return &TeamRepository{db: db}
}

// Create inserts a new team.
func (r *TeamRepository) Create(ctx context.Context, team *domain.Team) error {
	query := `
		INSERT INTO teams (org_id, name, description, created_by)
		VALUES ($1, $2, $3, $4)
		RETURNING id, created_at`
	return r.db.QueryRow(ctx, query, team.OrgID, team.Name, team.Description, team.CreatedBy).
		Scan(&team.ID, &team.CreatedAt)
}

// GetByID retrieves a team by ID.
// NOTE (#56 R28): the self-referencing tenant_id subquery below is a tautology (it compares the row's own tenant_id to itself) and provides NO tenant isolation by itself. Cross-tenant protection is enforced at the handler layer via validateObjectTenant; SQL-level hardening (caller tenant as bind param) is tracked in #56.
func (r *TeamRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.Team, error) {
	team := &domain.Team{}
	query := `SELECT id, org_id, name, description, created_by, created_at FROM teams WHERE id = $1 AND tenant_id = (SELECT tenant_id FROM teams WHERE id = $1)`
	err := r.db.QueryRow(ctx, query, id).Scan(&team.ID, &team.OrgID, &team.Name, &team.Description, &team.CreatedBy, &team.CreatedAt)
	if err != nil {
		return nil, mapErr(err, "team", id.String())
	}
	return team, nil
}

// ListByOrg lists teams within an organization.
// NOTE (#56 R28): self-referencing tenant_id subquery is a tautology - no tenant isolation by itself; handler-layer validateObjectTenant is the effective guard (see #56).
func (r *TeamRepository) ListByOrg(ctx context.Context, orgID uuid.UUID, limit, offset int) ([]*domain.Team, int, error) {
	// (#374 R179) COUNT(*) OVER() carries the full corpus total through
	// the paged query (#362 pattern) so the handler can expose truncation
	// instead of a silent 100-cap.
	query := `
		SELECT id, org_id, name, description, created_by, created_at, COUNT(*) OVER()
		FROM teams WHERE org_id = $1 AND tenant_id = (SELECT tenant_id FROM teams WHERE org_id = $1 LIMIT 1) ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`
	rows, err := r.db.Query(ctx, query, orgID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list teams: %w", err)
	}
	defer rows.Close()

	var teams []*domain.Team
	total := 0
	for rows.Next() {
		t := &domain.Team{}
		if err := rows.Scan(&t.ID, &t.OrgID, &t.Name, &t.Description, &t.CreatedBy, &t.CreatedAt, &total); err != nil {
			return nil, 0, err
		}
		teams = append(teams, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return teams, total, nil
}

// Delete removes a team.
func (r *TeamRepository) Delete(ctx context.Context, id uuid.UUID) error {
	cmd, err := r.db.Exec(ctx, `DELETE FROM teams WHERE id = $1 AND tenant_id = (SELECT tenant_id FROM teams WHERE id = $1)`, id)
	if err != nil {
		return fmt.Errorf("delete team: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return notFound("team", id.String())
	}
	return nil
}

func (r *TeamRepository) Update(ctx context.Context, team *domain.Team) error {
	cmd, err := r.db.Exec(ctx,
		`UPDATE teams SET name = $1, description = $2 WHERE id = $3 AND tenant_id = (SELECT tenant_id FROM teams WHERE id = $3)`,
		team.Name, team.Description, team.ID)
	if err != nil {
		return fmt.Errorf("update team: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return notFound("team", team.ID.String())
	}
	return nil
}
