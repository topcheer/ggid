-- 068 (#573 E1 E6): departments and teams gain the tenant_id column the
-- org repo queries have been filtering on since the #56 R28 notes.
--
-- Root cause: the tables were created tenant-less in 001_all_up.sql and
-- NO migration ever added the column, while dept_repo.go (6 sites) and
-- team_repo.go (4 sites) filter `tenant_id = (SELECT tenant_id FROM ...)`.
-- 047_rls_extend_coverage ENABLE RLS attempt on both tables silently
-- skipped via EXCEPTION-WHEN-OTHERS because the column was missing - that
-- silent-skip pattern is exactly how this drift stayed invisible. This
-- migration FAILS LOUDLY instead: if the backfill cannot anchor every row
-- to its organization's tenant, it raises instead of skipping.
--
-- Backfill: departments.org_id / teams.org_id are NOT NULL FKs to
-- organizations (ON DELETE CASCADE), so every row can be anchored to its
-- org's tenant. Orphaned org references (FK violated) abort the migration.

ALTER TABLE departments ADD COLUMN IF NOT EXISTS tenant_id UUID;
ALTER TABLE teams        ADD COLUMN IF NOT EXISTS tenant_id UUID;

UPDATE departments d
SET    tenant_id = o.tenant_id
FROM   organizations o
WHERE  d.org_id = o.id
  AND  d.tenant_id IS NULL;

UPDATE teams t
SET    tenant_id = o.tenant_id
FROM   organizations o
WHERE  t.org_id = o.id
  AND  t.tenant_id IS NULL;

-- Fail loudly on rows that could not be anchored (broken FK / drifted data).
DO $$
DECLARE
    orphan_depts INTEGER;
    orphan_teams INTEGER;
BEGIN
    SELECT COUNT(*) INTO orphan_depts FROM departments WHERE tenant_id IS NULL;
    SELECT COUNT(*) INTO orphan_teams FROM teams        WHERE tenant_id IS NULL;
    IF orphan_depts > 0 OR orphan_teams > 0 THEN
        RAISE EXCEPTION 'migration 068: % departments and % teams have no tenant anchor (orphaned org_id or NULL org tenant); resolve before proceeding',
            orphan_depts, orphan_teams;
    END IF;
END $$;

ALTER TABLE departments ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE teams        ALTER COLUMN tenant_id SET NOT NULL;

CREATE INDEX IF NOT EXISTS idx_depts_tenant       ON departments(tenant_id);
CREATE INDEX IF NOT EXISTS idx_depts_tenant_org   ON departments(tenant_id, org_id);
CREATE INDEX IF NOT EXISTS idx_teams_tenant       ON teams(tenant_id);
CREATE INDEX IF NOT EXISTS idx_teams_tenant_org   ON teams(tenant_id, org_id);

-- 047 attempted to enable tenant RLS on both tables but silently skipped
-- (column missing). Re-apply now that the column exists, matching 047's
-- policy text; guarded for databases where 047 already succeeded.
DO $$
BEGIN
    EXECUTE 'ALTER TABLE IF EXISTS departments ENABLE ROW LEVEL SECURITY';
    EXECUTE 'ALTER TABLE IF EXISTS departments FORCE ROW LEVEL SECURITY';
    EXECUTE 'DROP POLICY IF EXISTS tenant_isolation ON departments';
    EXECUTE 'CREATE POLICY tenant_isolation ON departments USING (tenant_id::text = current_setting(''app.tenant_id'', true))';

    EXECUTE 'ALTER TABLE IF EXISTS teams ENABLE ROW LEVEL SECURITY';
    EXECUTE 'ALTER TABLE IF EXISTS teams FORCE ROW LEVEL SECURITY';
    EXECUTE 'DROP POLICY IF EXISTS tenant_isolation ON teams';
    EXECUTE 'CREATE POLICY tenant_isolation ON teams USING (tenant_id::text = current_setting(''app.tenant_id'', true))';
END $$;
