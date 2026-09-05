-- (R155, sa-8/9) Covering composite index for the identity user list query:
-- pg_repo.go ListUsers runs `WHERE tenant_id = $1 AND deleted_at IS NULL
-- [AND status/ILIKE filters] ORDER BY created_at DESC LIMIT/OFFSET` plus a
-- per-page count(*) with the same predicate. The existing partial indexes
-- (idx_users_tenant ON (tenant_id) WHERE deleted_at IS NULL and
-- idx_users_created_at ON (created_at DESC)) each cover only half of the
-- predicate+sort, so the planner must sort a tenant slice or filter a
-- globally-sorted scan; this composite makes the tenant slice ordered by
-- created_at directly (and the count an index-only scan).

CREATE INDEX IF NOT EXISTS idx_users_tenant_created
    ON users (tenant_id, created_at DESC)
    WHERE deleted_at IS NULL;
