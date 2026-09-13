-- 069 (#578 R27): org role bindings gain a real table.
--
-- Root cause: the /api/v1/organizations/{id}/role-bindings surface
-- (POST 201 / GET / DELETE 204) persisted grants ONLY in a process-local
-- Go sync.Map (orgRoleBindings) - restart wiped every binding, multi-replica
-- deployments diverged per node, and the 201 Created contract implied a
-- durable resource that never existed. The surface is gated and validated
-- like real authorization data (R41 scopes, R170 cross-org delete + UUID
-- shape, R222 dispatch), so it gets a real tenant-scoped table.
--
-- tenant_id is derived from organizations via org_id at INSERT time by the
-- repo (checkOrgOwnership has already verified the org belongs to the
-- caller's tenant), and a backfill anchor guard mirrors 068's loud-fail
-- convention for any pre-existing rows (there are none today - the store
-- was in-memory - but the guard keeps future loads honest).

CREATE TABLE IF NOT EXISTS org_role_bindings (
    id         UUID PRIMARY KEY,
    tenant_id  UUID NOT NULL,
    org_id     UUID NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    user_id    UUID NOT NULL,
    role_id    UUID NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Loud anchor guard (068 convention): a tenant-less row can only come from
-- a manual insert or a torn write; refuse to leave it unscoped.
DO $$
DECLARE
    unanchored INT;
BEGIN
    SELECT COUNT(*) INTO unanchored FROM org_role_bindings rb
    LEFT JOIN organizations o ON o.id = rb.org_id
    WHERE rb.tenant_id IS NULL OR o.id IS NULL;
    IF unanchored > 0 THEN
        RAISE EXCEPTION 'migration 069: % org_role_bindings rows cannot be anchored to a tenant', unanchored;
    END IF;
END $$;

CREATE INDEX IF NOT EXISTS idx_org_role_bindings_tenant     ON org_role_bindings(tenant_id);
CREATE INDEX IF NOT EXISTS idx_org_role_bindings_tenant_org ON org_role_bindings(tenant_id, org_id);
CREATE INDEX IF NOT EXISTS idx_org_role_bindings_org        ON org_role_bindings(org_id);

-- Tenant isolation RLS (mirrors 047/068 coverage for org-owned tables).
ALTER TABLE org_role_bindings ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_role_bindings FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON org_role_bindings;
CREATE POLICY tenant_isolation ON org_role_bindings
    USING (tenant_id = current_setting('app.tenant_id', true)::uuid);
