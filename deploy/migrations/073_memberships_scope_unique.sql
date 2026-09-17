-- 073_memberships_scope_unique.sql
-- (#849 R57) org invite dedup TOCTOU: ExistsForScope (SELECT EXISTS) and
-- Create (bare INSERT) are separate statements with no unique constraint on
-- memberships, so two concurrent invites for the same (tenant, org, user,
-- dept, team) scope both passed the check, both inserted 'invited' rows,
-- and both could Activate - double active membership, inflated license
-- counts, and a revocation residue (Remove deletes by id; removing one row
-- leaves the twin active).
--
-- Step 1: demote existing live duplicates to 'removed' (the enum already
--         carries it - audit trail preserved, keep the earliest row).
-- Step 2: partial unique index over live scopes - the DB is now the final
--         arbiter; the service-side INSERT uses ON CONFLICT DO NOTHING.

WITH ranked AS (
    SELECT id,
           ROW_NUMBER() OVER (
               PARTITION BY tenant_id, org_id, user_id,
                            COALESCE(dept_id, '00000000-0000-0000-0000-000000000000'::uuid),
                            COALESCE(team_id, '00000000-0000-0000-0000-000000000000'::uuid)
               ORDER BY created_at ASC, id ASC
           ) AS rn
    FROM memberships
    WHERE status IN ('active', 'invited')
)
UPDATE memberships m
SET status = 'removed'
FROM ranked
WHERE ranked.id = m.id
  AND ranked.rn > 1;

CREATE UNIQUE INDEX IF NOT EXISTS uq_memberships_live_scope
    ON memberships (
        tenant_id, org_id, user_id,
        COALESCE(dept_id, '00000000-0000-0000-0000-000000000000'::uuid),
        COALESCE(team_id, '00000000-0000-0000-0000-000000000000'::uuid)
    )
    WHERE status IN ('active', 'invited');
