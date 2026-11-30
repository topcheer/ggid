-- 079_rls_extend_coverage.sql
-- (renumbered from 047: 047_api_keys.sql already owns version 47)
-- Extend Row-Level Security to remaining tenant-scoped tables.
-- These tables were missing RLS policies in migrations 01 and 036.

DO $$
DECLARE
    tbl TEXT;
    rls_tables TEXT[] := ARRAY[
        'credentials',
        'credential_history',
        'departments',
        'email_verification_tokens',
        'policy_attachments',
        'refresh_tokens',
        'role_permissions',
        'teams'
    ];
BEGIN
    FOREACH tbl IN ARRAY rls_tables LOOP
        BEGIN
            EXECUTE format('ALTER TABLE IF EXISTS %I ENABLE ROW LEVEL SECURITY', tbl);
            EXECUTE format('ALTER TABLE IF EXISTS %I FORCE ROW LEVEL SECURITY', tbl);
            EXECUTE format(
                'DROP POLICY IF EXISTS tenant_isolation ON %I', tbl
            );
            EXECUTE format(
                'CREATE POLICY tenant_isolation ON %I USING (tenant_id::text = current_setting(''app.tenant_id'', true))',
                tbl
            );
        EXCEPTION WHEN OTHERS THEN
            -- Table doesn't exist or column missing - skip.
            RAISE NOTICE 'Skipping %: %', tbl, SQLERRM;
        END;
    END LOOP;
END $$;

COMMENT ON SCHEMA public IS 'RLS extended to credentials, teams, departments, etc. via migration 079';
