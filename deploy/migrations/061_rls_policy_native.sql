-- 061_rls_policy_native.sql
-- (#219 R87) Replace the slow column-side ::text RLS policy predicates with
-- the 001-native cast-side form on every table carrying a tenant_isolation
-- policy.
--
-- Defect: 036 (and its successors 047/060 for later tables) created
--   USING (tenant_id::text = current_setting('app.tenant_id', true))
-- A column-side cast cannot be served by the tenant_id uuid btree indexes
-- (no compensating expression index exists), so policy-filtered statements
-- fall back to seq scans; because these are FOR ALL policies without
-- WITH CHECK, the USING expression is also inherited as WITH CHECK and runs
-- once per written row - on sessions and audit_events, the two highest-write
-- tables in the system. 001 originally created the fast form on users
-- (tenant_id = NULLIF(current_setting(...),'')::uuid); 036 dropped it.
--
-- This migration is dynamic: it rewrites EVERY existing tenant_isolation
-- policy (036 list, 047 extensions, 060 scim tables) to the native form
-- regardless of which migration installed it. Tables without the policy are
-- untouched. Failures abort the migration (migration-is-truth, cf. 060).

DO $$
DECLARE
    pol RECORD;
BEGIN
    FOR pol IN
        SELECT schemaname, tablename
        FROM pg_policies
        WHERE policyname = 'tenant_isolation'
    LOOP
        EXECUTE format('DROP POLICY tenant_isolation ON %I.%I',
                       pol.schemaname, pol.tablename);
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I.%I USING (tenant_id = NULLIF(current_setting(''app.tenant_id'', true), '''')::uuid)',
            pol.schemaname, pol.tablename);
    END LOOP;
END $$;

-- Runtime guard: the identity admin endpoint EnableRLS installs the same
-- policy; it is fixed in code (rls_handler.go) so it cannot reinstall the
-- slow form. This migration only repairs what is already on disk.
