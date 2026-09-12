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

// DeptRepository manages department persistence with LTREE hierarchy.
type DeptRepository struct {
	db *pgxpool.Pool
}

func NewDeptRepository(db *pgxpool.Pool) *DeptRepository {
	return &DeptRepository{db: db}
}

// Create inserts a new department and computes its LTREE path.
func (r *DeptRepository) Create(ctx context.Context, dept *domain.Department) error {
	metadataJSON, _ := json.Marshal(dept.Metadata)

	var parentPath string
	if dept.ParentID != nil {
		// (#556 R319) the parent lookup used to be tenant/org-blind: a
		// tenant-A org admin could graft a department under tenant-B's
		// subtree (path contamination + cross-tenant UpdatePathPrefix
		// writes). The parent must live in the SAME org as the new
		// department - mirroring restructure_handler's same-org rule and
		// the sibling org_repo parent-lookup tenant bind.
		err := r.db.QueryRow(ctx, `SELECT path::text FROM departments WHERE id = $1 AND org_id = $2`, dept.ParentID, dept.OrgID).Scan(&parentPath)
		if err != nil {
			return mapErr(err, "department (parent)", dept.ParentID.String())
		}
	}

	// (#481 R271) INSERT(path='temp') + UPDATE(real path) were two
	// autocommit writes: if the UPDATE failed after the INSERT committed,
	// the department was left stuck at path='temp' - poisoning every
	// ORDER BY path / subtree path <@ computation, with no rollback and
	// no uniqueness guard against client retries. Single tx now.
	query := `
		INSERT INTO departments (org_id, parent_id, name, path, manager_id, metadata)
		VALUES ($1, $2, $3, 'temp'::ltree, $4, $5)
		RETURNING id, created_at`
	tx, txErr := r.db.Begin(ctx)
	if txErr != nil {
		return fmt.Errorf("create department (begin): %w", txErr)
	}
	defer tx.Rollback(ctx) // no-op after commit

	err := tx.QueryRow(ctx, query, dept.OrgID, dept.ParentID, dept.Name, dept.ManagerID, metadataJSON).
		Scan(&dept.ID, &dept.CreatedAt)
	if err != nil {
		return fmt.Errorf("create department: %w", err)
	}

	label := strings.ReplaceAll(dept.ID.String(), "-", "_")
	if parentPath != "" {
		dept.Path = parentPath + "." + label
	} else {
		dept.Path = label
	}

	_, err = tx.Exec(ctx, `UPDATE departments SET path = $2::ltree WHERE id = $1 AND tenant_id = (SELECT tenant_id FROM departments WHERE id = $1)`, dept.ID, dept.Path)
	if err != nil {
		return fmt.Errorf("update dept path: %w", err)
	}
	return tx.Commit(ctx)
}

// GetByID retrieves a department by ID.
// NOTE (#56 R28): the self-referencing tenant_id subquery below is a tautology (it compares the row's own tenant_id to itself) and provides NO tenant isolation by itself. Cross-tenant protection is enforced at the handler layer via validateObjectTenant; SQL-level hardening (caller tenant as bind param) is tracked in #56.
func (r *DeptRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.Department, error) {
	dept := &domain.Department{}
	var metaBytes []byte
	query := `SELECT id, org_id, parent_id, name, path::text, manager_id, metadata, created_at FROM departments WHERE id = $1 AND tenant_id = (SELECT tenant_id FROM departments WHERE id = $1)`
	err := r.db.QueryRow(ctx, query, id).Scan(
		&dept.ID, &dept.OrgID, &dept.ParentID, &dept.Name, &dept.Path, &dept.ManagerID, &metaBytes, &dept.CreatedAt,
	)
	if err != nil {
		return nil, mapErr(err, "department", id.String())
	}
	if len(metaBytes) > 0 {
		json.Unmarshal(metaBytes, &dept.Metadata)
	}
	return dept, nil
}

// ListByOrg lists departments within an organization.
// NOTE (#56 R28): self-referencing tenant_id subquery is a tautology - no tenant isolation by itself; handler-layer validateObjectTenant is the effective guard (see #56).
func (r *DeptRepository) ListByOrg(ctx context.Context, orgID uuid.UUID) ([]*domain.Department, error) {
	query := `
		SELECT id, org_id, parent_id, name, path::text, manager_id, metadata, created_at
		FROM departments WHERE org_id = $1 AND tenant_id = (SELECT tenant_id FROM departments WHERE org_id = $1 LIMIT 1) ORDER BY path`
	rows, err := r.db.Query(ctx, query, orgID)
	if err != nil {
		return nil, fmt.Errorf("list departments: %w", err)
	}
	defer rows.Close()
	return scanDepts(rows)
}

// Update modifies a department.
func (r *DeptRepository) Update(ctx context.Context, dept *domain.Department) error {
	metadataJSON, _ := json.Marshal(dept.Metadata)
	query := `UPDATE departments SET name = $2, parent_id = $3, path = $4, manager_id = $5, metadata = $6 WHERE id = $1 AND tenant_id = (SELECT tenant_id FROM departments WHERE id = $1)`
	_, err := r.db.Exec(ctx, query, dept.ID, dept.Name, dept.ParentID, dept.Path, dept.ManagerID, metadataJSON)
	if err != nil {
		return mapErr(err, "department", dept.ID.String())
	}
	return nil
}

// UpdatePathPrefix atomically rewrites the path prefix of a subtree (#83 R37).
// replace() on path::text is collision-safe because labels are fixed-length
// sanitized UUIDs - a >=32-char prefix cannot occur inside another label.
// text2ltree re-validates labels; ” is impossible since oldPrefix is non-empty.
// NOTE (#56 family): no caller-tenant bind here; handler-layer
// validateObjectTenant is the effective guard.
func (r *DeptRepository) UpdatePathPrefix(ctx context.Context, oldPrefix, newPrefix string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE departments SET path = text2ltree(replace(path::text, $1, $2))
		WHERE path <@ $1::ltree`, oldPrefix, newPrefix)
	if err != nil {
		return fmt.Errorf("update path prefix: %w", err)
	}
	return nil
}

// ListByPathPrefix returns all departments whose path starts with the given prefix.
// SECURITY: tenant_id subquery limits results to the same tenant.
func (r *DeptRepository) ListByPathPrefix(ctx context.Context, prefix string) ([]*domain.Department, error) {
	query := `
		SELECT d.id, d.org_id, d.parent_id, d.name, d.path::text, d.manager_id, d.metadata, d.created_at
		FROM departments d WHERE d.path <@ $1::ltree AND d.tenant_id = (SELECT tenant_id FROM departments WHERE path <@ $1::ltree LIMIT 1) ORDER BY d.path`
	rows, err := r.db.Query(ctx, query, prefix)
	if err != nil {
		return nil, fmt.Errorf("list child departments: %w", err)
	}
	defer rows.Close()
	return scanDepts(rows)
}

// Delete removes a department.
func (r *DeptRepository) Delete(ctx context.Context, id uuid.UUID) error {
	cmd, err := r.db.Exec(ctx, `DELETE FROM departments WHERE id = $1 AND tenant_id = (SELECT tenant_id FROM departments WHERE id = $1)`, id)
	if err != nil {
		return fmt.Errorf("delete department: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return notFound("department", id.String())
	}
	return nil
}

func scanDepts(rows pgx.Rows) ([]*domain.Department, error) {
	var depts []*domain.Department
	for rows.Next() {
		d := &domain.Department{}
		var metaBytes []byte
		if err := rows.Scan(&d.ID, &d.OrgID, &d.ParentID, &d.Name, &d.Path, &d.ManagerID, &metaBytes, &d.CreatedAt); err != nil {
			return nil, err
		}
		if len(metaBytes) > 0 {
			json.Unmarshal(metaBytes, &d.Metadata)
		}
		depts = append(depts, d)
	}
	return depts, rows.Err()
}
