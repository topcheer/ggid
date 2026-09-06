-- (#370 R176) Reconcile the runtime-created scim_groups shape into the
-- migration-truth schema: the store persists members as a JSONB column
-- (see groups_store.go dbUpdateGroup), but 004_scim_groups.sql never had
-- that column - on a migration-managed DB the UPDATE targeted a
-- nonexistent column while the runtime ensureGroupSchema created it only
-- on fresh databases (silent EnsureSchema drift). Migration is the single
-- truth: declare the column here.
ALTER TABLE scim_groups ADD COLUMN IF NOT EXISTS members JSONB NOT NULL DEFAULT '[]';
