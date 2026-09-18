-- (#890 R30) Composite index backing the NHI inventory list query.
-- nhi_pg_repo.go ListNHI runs `WHERE tenant_id = $1 [AND type/status]
-- ORDER BY created_at DESC LIMIT/OFFSET` (#890 pushed the filters and the
-- bound down to SQL). The pre-existing single-column indexes
-- (idx_nhi_tenant, idx_nhi_status) each cover only half of the
-- predicate+sort, so the planner must sort a tenant slice on every request;
-- this composite hands it the tenant slice pre-ordered by created_at.
-- The nhi_identities table itself is created by the service's EnsureSchema
-- (no prior migration exists); the DDL is repeated here, fully idempotent,
-- so migration-only fresh databases converge to the same schema shape.

CREATE TABLE IF NOT EXISTS nhi_identities (
    id         TEXT PRIMARY KEY,
    tenant_id  UUID,
    type       TEXT NOT NULL DEFAULT 'service_account',
    name       TEXT NOT NULL,
    status     TEXT NOT NULL DEFAULT 'active',
    owner      TEXT DEFAULT '',
    metadata   JSONB DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used  TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_nhi_tenant ON nhi_identities(tenant_id);
CREATE INDEX IF NOT EXISTS idx_nhi_status ON nhi_identities(status);

CREATE INDEX IF NOT EXISTS idx_nhi_tenant_created
    ON nhi_identities(tenant_id, created_at DESC);
