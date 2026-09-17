package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OrgRepository manages organization tree persistence using LTREE.
type OrgRepository struct {
	db *pgxpool.Pool
}

func NewOrgRepository(db *pgxpool.Pool) *OrgRepository {
	return &OrgRepository{db: db}
}

func ltreeLabel(id uuid.UUID) string {
	return strings.ReplaceAll(id.String(), "-", "_")
}

// Create inserts a new organization and computes its LTREE path.
// CountChildren (#816 R44): stats paged the ENTIRE tenant org table into
// memory to count one org's children in Go (10k orgs = 50 round trips per
// request); one COUNT with the parent predicate replaces it.
func (r *OrgRepository) CountChildren(ctx context.Context, tenantID, parentID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM organizations WHERE tenant_id = $1 AND parent_id = $2`,
		tenantID, parentID).Scan(&n)
	return n, err
}

func (r *OrgRepository) Create(ctx context.Context, org *domain.Organization) error {
	metaJSON, _ := json.Marshal(org.Metadata)

	var parentPath string
	if org.ParentID != nil {
		err := r.db.QueryRow(ctx, `SELECT path::text FROM organizations WHERE id = $1 AND tenant_id = $2`, org.ParentID, org.TenantID).Scan(&parentPath)
		if err != nil {
			return mapErr(err, "organization (parent)", org.ParentID.String())
		}
	}

	// Insert with temp path, then update with real computed path.
	query := `
		INSERT INTO organizations (tenant_id, parent_id, name, path, metadata)
		VALUES ($1, $2, $3, 'temp'::ltree, $4)
		RETURNING id, created_at, updated_at`
	err := r.db.QueryRow(ctx, query, org.TenantID, org.ParentID, org.Name, metaJSON).
		Scan(&org.ID, &org.CreatedAt, &org.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create organization: %w", err)
	}

	label := ltreeLabel(org.ID)
	if parentPath != "" {
		org.Path = parentPath + "." + label
	} else {
		org.Path = label
	}

	// (#573 E1 R328 batch-2) was a same-row tautological subquery (#56
	// family); the row's own tenant (written by the INSERT above) is bound.
	_, err = r.db.Exec(ctx, `UPDATE organizations SET path = $2::ltree WHERE id = $1 AND tenant_id = $3`, org.ID, org.Path, org.TenantID)
	if err != nil {
		return fmt.Errorf("update org path: %w", err)
	}
	return nil
}

// GetByID retrieves an organization by ID.
// (#573 E1 R328 batch-2) the old self-referencing tenant subquery was a
// tautology (#56 family; the prior SECURITY comment claiming BOLA
// protection was wrong). tenantID is now a bound parameter: a non-nil
// caller tenant pins the read; nil = pre-guard validation load (gRPC
// legacy no-metadata mode, guarded by validateObjectTenant upstream).
func (r *OrgRepository) GetByID(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Organization, error) {
	org := &domain.Organization{}
	var metaBytes []byte
	query := `SELECT id, tenant_id, parent_id, name, path::text, metadata, created_at, updated_at FROM organizations WHERE id = $1 AND ($2::uuid IS NULL OR tenant_id = $2::uuid)`
	err := r.db.QueryRow(ctx, query, id, tenantID).Scan(
		&org.ID, &org.TenantID, &org.ParentID, &org.Name, &org.Path, &metaBytes, &org.CreatedAt, &org.UpdatedAt,
	)
	if err != nil {
		return nil, mapErr(err, "organization", id.String())
	}
	if len(metaBytes) > 0 {
		json.Unmarshal(metaBytes, &org.Metadata)
	}
	return org, nil
}

// ListByTenant lists organizations with pagination.
func (r *OrgRepository) ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*domain.Organization, error) {
	query := `
		SELECT id, tenant_id, parent_id, name, path::text, metadata, created_at, updated_at
		FROM organizations WHERE tenant_id = $1
		ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3`
	rows, err := r.db.Query(ctx, query, tenantID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	defer rows.Close()
	return scanOrgRows(rows)
}

// GetSubTree returns all descendants using LTREE <@ operator.
func (r *OrgRepository) GetSubTree(ctx context.Context, tenantID, rootID uuid.UUID) ([]*domain.Organization, error) {
	// (#485(F) R276) was a 1+1 pattern: QueryRow for the root path, then
	// Query with that path. A scalar subquery collapses it to one round
	// trip. 404-vs-empty distinction is preserved WITHOUT a second query:
	// ltree <@ is reflexive (root <@ root is TRUE), so an existing root
	// always yields >= 1 row (itself); a missing/cross-tenant root makes
	// the subquery NULL, and `path <@ NULL` filters everything out.
	query := `
		SELECT id, tenant_id, parent_id, name, path::text, metadata, created_at, updated_at
		FROM organizations
		WHERE tenant_id = $1 AND path <@ (SELECT path FROM organizations WHERE id = $2 AND tenant_id = $1)
		ORDER BY path`
	rows, err := r.db.Query(ctx, query, tenantID, rootID)
	if err != nil {
		return nil, fmt.Errorf("get subtree: %w", err)
	}
	defer rows.Close()
	orgs, err := scanOrgRows(rows)
	if err != nil {
		return nil, err
	}
	if len(orgs) == 0 {
		return nil, mapErr(pgx.ErrNoRows, "organization", rootID.String())
	}
	return orgs, nil
}

// Update modifies an organization.
func (r *OrgRepository) Update(ctx context.Context, org *domain.Organization) error {
	metaJSON, _ := json.Marshal(org.Metadata)
	// (#573 E1 R328 batch-2) bind the loaded row's tenant explicitly
	// (post-guard mutation; was a same-row tautological subquery).
	query := `UPDATE organizations SET name = $2, path = $3::ltree, metadata = $4, updated_at = NOW() WHERE id = $1 AND tenant_id = $5 RETURNING updated_at`
	err := r.db.QueryRow(ctx, query, org.ID, org.Name, org.Path, metaJSON, org.TenantID).Scan(&org.UpdatedAt)
	if err != nil {
		return mapErr(err, "organization", org.ID.String())
	}
	return nil
}

// Delete removes an organization (cascade deletes children).
// (#573 E1 R328 batch-2) caller tenant as strict bound parameter
// (fail-closed on mismatch; was a same-row tautological subquery).
func (r *OrgRepository) Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	cmd, err := r.db.Exec(ctx, `DELETE FROM organizations WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		return fmt.Errorf("delete organization: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return notFound("organization", id.String())
	}
	return nil
}

func scanOrgRows(rows pgx.Rows) ([]*domain.Organization, error) {
	var orgs []*domain.Organization
	for rows.Next() {
		org := &domain.Organization{}
		var metaBytes []byte
		if err := rows.Scan(&org.ID, &org.TenantID, &org.ParentID, &org.Name, &org.Path, &metaBytes, &org.CreatedAt, &org.UpdatedAt); err != nil {
			return nil, err
		}
		if len(metaBytes) > 0 {
			json.Unmarshal(metaBytes, &org.Metadata)
		}
		orgs = append(orgs, org)
	}
	return orgs, rows.Err()
}
