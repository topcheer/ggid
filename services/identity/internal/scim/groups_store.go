package scim

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// groups_store.go — Task-C: PostgreSQL persistence for SCIM Groups.
// Previously groups were created/updated only in process memory (or not at
// all), so Pod restarts lost them and replicas diverged. API shape is
// unchanged; only the storage layer is replaced.

var groupSchemaOnce sync.Once

// ensureGroupSchema creates the scim_groups table exactly once per process.
func ensureGroupSchema(ctx context.Context, pool *pgxpool.Pool) {
	groupSchemaOnce.Do(func() {
		// (#370 sa-88 note) deploy/migrations never mirrors the scim
		// files, so on that path the runtime ensure is the only schema
		// source - make it self-healing for the members column in case an
		// older shape exists (migration 005 covers the Makefile path).
		_, _ = pool.Exec(ctx, `
			CREATE TABLE IF NOT EXISTS scim_groups (
				id           TEXT PRIMARY KEY,
				tenant_id    UUID,
				display_name TEXT NOT NULL,
				members      JSONB NOT NULL DEFAULT '[]',
				created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
				updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
			);
			CREATE INDEX IF NOT EXISTS idx_scim_groups_tenant ON scim_groups(tenant_id);
			ALTER TABLE scim_groups ADD COLUMN IF NOT EXISTS members JSONB NOT NULL DEFAULT '[]';
		`)
	})
}

// dbCreateGroup inserts a new SCIM group.
func dbCreateGroup(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, g *SCIMGroup) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO scim_groups (id, tenant_id, display_name)
		VALUES ($1, $2, $3)
		ON CONFLICT (id) DO UPDATE SET display_name = EXCLUDED.display_name, created_at = now()
	`, g.ID, tenantID, g.DisplayName)
	return err
}

// dbGetGroup loads a SCIM group by ID. Returns nil when not found.
func dbGetGroup(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, id string) (*SCIMGroup, error) {
	var displayName string
	var membersJSON []byte
	var updatedAt time.Time
	err := pool.QueryRow(ctx, `
		SELECT display_name, COALESCE(members, '[]'::jsonb), updated_at FROM scim_groups WHERE id = $1 AND tenant_id = $2
	`, id, tenantID).Scan(&displayName, &membersJSON, &updatedAt)
	if err != nil {
		return nil, err
	}
	g := &SCIMGroup{
		Schemas:      []string{"urn:ietf:params:scim:schemas:core:2.0:Group"},
		ID:           id,
		DisplayName:  displayName,
		Meta:         SCIMMeta{ResourceType: "Group", Location: "/scim/v2/Groups/" + id},
		rowUpdatedAt: updatedAt,
	}
	// (#370 R176) load EXISTING members: dbGetGroup used to select only
	// display_name, so every PATCH started from Members=nil and the
	// wholesale update silently DROPPED all stored members - a PATCH 'add'
	// was a destructive replace in disguise.
	if len(membersJSON) > 0 {
		_ = json.Unmarshal(membersJSON, &g.Members)
	}
	return g, nil
}

// dbListGroups returns all persisted SCIM groups for a tenant.
// Fail-closed: if tenantID is uuid.Nil, returns empty to prevent cross-tenant leak.
func dbListGroups(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID) ([]SCIMGroup, error) {
	if tenantID == uuid.Nil {
		return nil, nil
	}
	// (#572 R327) cap: SCIM groups grow unbounded with IdP sync.
	query := `SELECT id, display_name FROM scim_groups WHERE tenant_id = $1 ORDER BY display_name LIMIT 1000`
	rows, err := pool.Query(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCIMGroup
	for rows.Next() {
		var (
			id, name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			continue
		}
		g := SCIMGroup{
			Schemas:     []string{"urn:ietf:params:scim:schemas:core:2.0:Group"},
			ID:          id,
			DisplayName: name,
			Meta:        SCIMMeta{ResourceType: "Group", Location: "/scim/v2/Groups/" + id},
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// errGroupCASConflict signals the optimistic-lock CAS in dbUpdateGroup
// lost the race (#886 R28): the row changed between the caller's read and
// write, so the update affected zero rows.
var errGroupCASConflict = errors.New("scim group concurrent modification")

// IsGroupCASConflict reports whether err is the group optimistic-lock
// conflict sentinel (#886 R28).
func IsGroupCASConflict(err error) bool { return errors.Is(err, errGroupCASConflict) }

// dbUpdateGroup persists display name + members for an existing group.
// (#886 R28) optimistic-lock CAS on updated_at: the PATCH flow is
// load -> merge members -> wholesale UPDATE, so two concurrent PATCHes
// (e.g. IdP connector retries) both started from the old row and the
// second write silently dropped the first one's members - a lost
// authorization with no error signal. The CAS turns that into an
// explicit 412 the connector retries; the user-path canon
// (replaceUser's CheckIfatch -> 412) does the same via If-Match.
func dbUpdateGroup(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, g *SCIMGroup) error {
	members, err := json.Marshal(g.Members)
	if err != nil {
		return err
	}
	cmd, err := pool.Exec(ctx, `
		UPDATE scim_groups SET display_name = $2, members = $3, updated_at = $4
		WHERE id = $1 AND tenant_id = $5 AND updated_at = $6
	`, g.ID, g.DisplayName, members, time.Now(), tenantID, g.rowUpdatedAt)
	if err != nil {
		return err
	}
	if cmd.RowsAffected() == 0 {
		return errGroupCASConflict
	}
	return nil
}

// dbDeleteGroup removes a SCIM group by ID.
func dbDeleteGroup(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, id string) error {
	_, err := pool.Exec(ctx, `DELETE FROM scim_groups WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	return err
}
