-- 060_rls_integrity.sql
-- (#183 R72) Repair migration 036's structurally broken RLS layer.
--
-- Defects being repaired (see issue #183):
-- (1) Five listed tables have NO tenant_id column (user_roles per 001,
--     soar_playbooks, soar_executions, hr_sync_log,
--     user_behavioral_baselines): 036 ENABLE+FORCE RLS succeeded but
--     CREATE POLICY ... USING (tenant_id::text = ...) failed on the missing
--     column, and the per-table EXCEPTION WHEN OTHERS swallowed it. Result:
--     FORCE RLS with ZERO policies - a hard deny-all in any hardened
--     non-superuser deployment. Until those tables gain a tenant_id column
--     (user_roles can derive it via roles.tenant_id) RLS is DISABLED on
--     them so behavior is correct everywhere; re-enable with the policy
--     when the column lands.
-- (2) 036 listed phantom/mismatched names: 'groups'/'group_members' never
--     existed (the real SCIM tables are scim_groups/scim_group_members,
--     which DO have tenant_id) and oauth_tokens/threat_indicators/
--     scim_targets/device_certificates/encrypted_fields have no CREATE
--     TABLE anywhere. ALTER TABLE IF EXISTS silently no-oped. The REAL scim
--     tables get the isolation 036 intended. Unlike 036, failures here are
--     NOT swallowed - a failing policy on an existing table aborts the
--     migration (migration-is-truth).

-- (1) disarm the forced-RLS-with-zero-policies state.
DO $$
DECLARE tbl TEXT;
BEGIN
    FOREACH tbl IN ARRAY ARRAY[
        'user_roles', 'soar_playbooks', 'soar_executions',
        'hr_sync_log', 'user_behavioral_baselines'
    ] LOOP
        EXECUTE format('ALTER TABLE IF EXISTS %I NO FORCE ROW LEVEL SECURITY', tbl);
        EXECUTE format('ALTER TABLE IF EXISTS %I DISABLE ROW LEVEL SECURITY', tbl);
    END LOOP;
END $$;

-- (2) apply the intended tenant isolation to the REAL scim tables.
-- The tables are app-owned (identity service scim groups_store / migration
-- 004 create them IF NOT EXISTS) and may NOT exist yet when this migration
-- runs - the replay proved the existence guard alone leaves them RLS-less
-- forever. Create them here first (schema mirrors 004 exactly; the app's
-- IF NOT EXISTS accepts a pre-existing table) so the isolation is armed at
-- migration time regardless of service startup order.
CREATE TABLE IF NOT EXISTS scim_groups (
    id           UUID PRIMARY KEY,
    tenant_id    UUID NOT NULL,
    display_name VARCHAR(255) NOT NULL,
    external_id  VARCHAR(255),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at   TIMESTAMPTZ,

    CONSTRAINT uq_scim_groups_tenant_display UNIQUE (tenant_id, display_name),
    CONSTRAINT uq_scim_groups_tenant_external UNIQUE (tenant_id, external_id)
);
CREATE INDEX IF NOT EXISTS idx_scim_groups_tenant ON scim_groups(tenant_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_scim_groups_display ON scim_groups(tenant_id, display_name) WHERE deleted_at IS NULL;
CREATE TABLE IF NOT EXISTS scim_group_members (
    id         UUID PRIMARY KEY,
    tenant_id  UUID NOT NULL,
    group_id   UUID NOT NULL REFERENCES scim_groups(id) ON DELETE CASCADE,
    user_id    UUID NOT NULL,
    user_type  VARCHAR(50) NOT NULL DEFAULT 'User',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ,

    CONSTRAINT uq_scim_group_members UNIQUE (tenant_id, group_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_scim_group_members_group ON scim_group_members(group_id, tenant_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_scim_group_members_user ON scim_group_members(user_id, tenant_id) WHERE deleted_at IS NULL;

DO $$
BEGIN
    IF to_regclass('public.scim_groups') IS NOT NULL THEN
        ALTER TABLE scim_groups ENABLE ROW LEVEL SECURITY;
        ALTER TABLE scim_groups FORCE ROW LEVEL SECURITY;
        DROP POLICY IF EXISTS tenant_isolation ON scim_groups;
        CREATE POLICY tenant_isolation ON scim_groups
            USING (tenant_id::text = current_setting('app.tenant_id', true));
    END IF;
    IF to_regclass('public.scim_group_members') IS NOT NULL THEN
        ALTER TABLE scim_group_members ENABLE ROW LEVEL SECURITY;
        ALTER TABLE scim_group_members FORCE ROW LEVEL SECURITY;
        DROP POLICY IF EXISTS tenant_isolation ON scim_group_members;
        CREATE POLICY tenant_isolation ON scim_group_members
            USING (tenant_id::text = current_setting('app.tenant_id', true));
    END IF;
END $$;
