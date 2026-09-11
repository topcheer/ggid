-- (#499 R287) Composite indexes for the policy_map family and admin list
-- sorts (sa-257 lane 1), plus the scim_sync_log schema drift repair the
-- sweep surfaced while verifying columns.
--
-- The policy_map repo (services/identity/internal/server/policy_map_repo.go)
-- serves a per-request `WHERE tenant_id = $1 ORDER BY created_at DESC
-- LIMIT 200` against every table in its allowlist. identity_attestations
-- (030) had ZERO indexes (PK only), so each request was a full-table scan
-- on tables whose own code comment records them as growing monotonically
-- with no cleanup. roles and oauth_clients list queries sort by created_at
-- DESC with only a plain tenant_id index (fetch-all-then-sort per page).
--
-- scim_sync_log has TWO conflicting DDLs - 050 (id UUID, executed_at, no
-- tenant_id/data/created_at) and the outbound client's EnsureSchema (id
-- TEXT, executed_at, no tenant_id/data/created_at) - while the policy_map
-- StoreWithTenant path INSERTs (id, tenant_id, data, created_at) into it
-- (scim_target_handler.go full-sync): the columns do not exist, so the
-- store failed at runtime with its error silently dropped (handlers
-- reported "synced" while nothing was written - fabricated-persistence
-- family). The generic columns are added here so both the store and the
-- tenant-scoped list actually work; the outbound client's own columns are
-- untouched.

ALTER TABLE scim_sync_log
    ADD COLUMN IF NOT EXISTS tenant_id UUID,
    ADD COLUMN IF NOT EXISTS data JSONB DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ DEFAULT now();

CREATE INDEX IF NOT EXISTS idx_scim_sync_log_tenant_created
    ON scim_sync_log (tenant_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_identity_attestations_tenant_created
    ON identity_attestations (tenant_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_roles_tenant_created
    ON roles (tenant_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_oauth_clients_tenant_created
    ON oauth_clients (tenant_id, created_at DESC);
