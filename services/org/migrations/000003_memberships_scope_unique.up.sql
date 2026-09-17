-- 000003_memberships_scope_unique.up.sql
-- (#849 R57) org service track mirror of deploy/migrations/073: partial
-- unique index over live membership scopes closes the invite-dedup TOCTOU
-- (ExistsForScope + bare INSERT across two statements). Existing live
-- duplicates are demoted to 'removed' first (earliest row wins).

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
