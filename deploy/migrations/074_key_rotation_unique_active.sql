-- (#856/#857 R60) key_rotation_log: repair the 050 column drift and
-- enforce the single-active invariant at the storage layer.
--
-- 050_missing_feature_tables.sql created this table WITHOUT
-- old_key_id/new_key_id/grace_expires_at; when the migration chain runs
-- before the service's EnsureSchema, CREATE TABLE IF NOT EXISTS silently
-- no-ops and every Rotate INSERT 42703s (key rotation fully broken).
-- Migration is the single source of schema truth - the columns are
-- restored here, idempotently.

ALTER TABLE key_rotation_log ADD COLUMN IF NOT EXISTS old_key_id TEXT;
ALTER TABLE key_rotation_log ADD COLUMN IF NOT EXISTS new_key_id TEXT;
ALTER TABLE key_rotation_log ADD COLUMN IF NOT EXISTS grace_expires_at TIMESTAMPTZ;

-- (#856 R60) dedupe legacy double-active rows (keep the newest per
-- key_type) BEFORE the unique index, mirroring EnsureSchema.
UPDATE key_rotation_log k SET status='grace'
WHERE k.status='active'
  AND k.id NOT IN (SELECT id FROM key_rotation_log
                   WHERE status='active' AND key_type = k.key_type
                   ORDER BY rotated_at DESC LIMIT 1);

-- Storage-level backstop for the Rotate() UPDATE-then-INSERT race: under
-- READ COMMITTED the second tx's UPDATE re-check skips the old row but
-- never sees the winner's new active row, so only a partial unique index
-- can stop the double-active INSERT.
CREATE UNIQUE INDEX IF NOT EXISTS uq_key_rotation_active
    ON key_rotation_log(key_type) WHERE status='active';
