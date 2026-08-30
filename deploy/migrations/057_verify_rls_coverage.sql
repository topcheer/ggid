-- 057_verify_rls_coverage.sql
-- (#29) Self-healing verification + honest inventory of RLS coverage.
--
-- Background: migrations 036/047 wrapped each table's ENABLE+FORCE+CREATE
-- POLICY in PL/pgSQL EXCEPTION blocks (= subtransactions). When CREATE
-- POLICY failed (missing tenant_id column), the whole block rolled back -
-- leaving those tables silently RLS-OFF while the migrations' COMMENTs
-- claim coverage. Verified on a fresh database in review round R16:
-- 13 of 036's 25 intended tables lack tenant_id (groups, group_members,
-- user_roles, oauth_tokens, threat_indicators, scim_targets,
-- device_posture_scores, soar_playbooks, soar_executions, hr_sync_log,
-- device_certificates, encrypted_fields, user_behavioral_baselines) plus
-- 047's four (departments, teams, policy_attachments, role_permissions);
-- email_verification_tokens is excluded by design (hash-consumed).
--
-- The migration runner is version-only (no checksum), so editing 036/047
-- would silently no-op on already-migrated environments; hence this
-- separate migration. Scope is the INTENDED 036/047 set only; other
-- tenant_id-bearing tables are NOT forced here (forcing them could break
-- system-level cross-tenant readers) - they are inventoried as WARNINGs.
--   1. HEAL: intended tables that HAVE tenant_id: enable + force RLS and
--      (re-)create the standard policy when none exists.
--   2. ASSERT: EXCEPTION if such a table is still unprotected after
--      healing.
--   3. INVENTORY (non-blocking): WARNING for intended-but-columnless
--      tables (RLS-OFF pending product decision on tenant_id columns,
--      tracked in #29) and for unintended tenant_id-bearing tables.

DO $$
DECLARE
    intended TEXT[] := ARRAY[
        -- 036_rls_tenant_isolation
        'users', 'groups', 'group_members', 'roles', 'user_roles',
        'sessions', 'audit_events', 'oauth_clients', 'oauth_tokens',
        'policies', 'risk_scores', 'threat_indicators', 'consent_records',
        'scim_targets', 'device_posture_scores', 'soar_playbooks',
        'soar_executions', 'hr_connectors', 'hr_sync_log',
        'device_certificates', 'encrypted_fields', 'user_behavioral_baselines',
        'wasm_plugins', 'policy_decisions', 'risk_policies',
        -- 047_rls_extend_coverage (tenant-scoped subset)
        'credentials', 'credential_history', 'refresh_tokens'
    ];
    columnless TEXT[] := ARRAY[
        -- 047 attempt list without tenant_id (subtransaction rollback left
        -- them RLS-OFF) + 036 tables verified columnless on fresh DB (R16).
        'departments', 'teams', 'policy_attachments', 'role_permissions',
        'groups', 'group_members', 'user_roles', 'oauth_tokens',
        'threat_indicators', 'scim_targets', 'device_posture_scores',
        'soar_playbooks', 'soar_executions', 'hr_sync_log',
        'device_certificates', 'encrypted_fields', 'user_behavioral_baselines'
    ];
    tbl TEXT;
    has_col BOOLEAN;
    exists_tbl BOOLEAN;
    gap TEXT;
BEGIN
    FOREACH tbl IN ARRAY intended LOOP
        SELECT
            EXISTS (SELECT 1 FROM information_schema.columns
                    WHERE table_schema = 'public' AND table_name = tbl
                      AND column_name = 'tenant_id'),
            EXISTS (SELECT 1 FROM information_schema.tables
                    WHERE table_schema = 'public' AND table_name = tbl)
        INTO has_col, exists_tbl;
        IF NOT exists_tbl THEN
            RAISE WARNING '057: intended table % does not exist yet (skipped)', tbl;
            CONTINUE;
        END IF;
        IF NOT has_col THEN
            IF tbl = ANY (columnless) THEN
                RAISE WARNING '057: intended table % lacks tenant_id - RLS-OFF (subtransaction rollback in 036/047); product decision pending, #29', tbl;
            ELSE
                RAISE EXCEPTION '057: intended RLS table % lacks tenant_id column - schema drift vs 036/047 design', tbl;
            END IF;
            CONTINUE;
        END IF;

        -- 1. Heal.
        BEGIN
            EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', tbl);
            EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', tbl);
            IF NOT EXISTS (
                SELECT 1 FROM pg_policies
                WHERE schemaname = 'public' AND tablename = tbl
            ) THEN
                EXECUTE format(
                    'CREATE POLICY tenant_isolation ON public.%I USING (tenant_id = NULLIF(current_setting(''app.tenant_id'', true), '''')::uuid)',
                    tbl);
            END IF;
        EXCEPTION WHEN OTHERS THEN
            RAISE EXCEPTION '057: failed to enforce RLS on %: % [%]', tbl, SQLERRM, SQLSTATE;
        END;
    END LOOP;

    -- 2. Assertion pass over the healable (columned) subset.
    SELECT string_agg(t.tbl, ', ') INTO gap
    FROM (SELECT unnest(intended) AS tbl) t
    JOIN information_schema.tables it
         ON it.table_schema = 'public' AND it.table_name = t.tbl
    WHERE EXISTS (SELECT 1 FROM information_schema.columns c
                  WHERE c.table_schema='public' AND c.table_name=t.tbl
                    AND c.column_name='tenant_id')
      AND (NOT EXISTS (
            SELECT 1 FROM pg_class c
            JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE n.nspname = 'public' AND c.relname = t.tbl AND c.relrowsecurity
        ) OR NOT EXISTS (
            SELECT 1 FROM pg_policies p
            WHERE p.schemaname = 'public' AND p.tablename = t.tbl
        ));
    IF gap IS NOT NULL THEN
        RAISE EXCEPTION '057: RLS coverage gap after healing: %', gap;
    END IF;

    -- 3b. Unintended tenant_id-bearing tables: informational only.
    FOR tbl IN
        SELECT c.relname
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        JOIN information_schema.columns col
             ON col.table_schema = n.nspname AND col.table_name = c.relname
        WHERE n.nspname = 'public' AND c.relkind = 'r'
          AND col.column_name = 'tenant_id'
          AND c.relname <> ALL (intended)
    LOOP
        RAISE WARNING '057: tenant_id-bearing table % is outside the 036/047 RLS set and NOT forced (informational - triage in #29)', tbl;
    END LOOP;
END $$;
