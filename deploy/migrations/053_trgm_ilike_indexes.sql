-- Accelerate ILIKE '%term%' searches (leading wildcard) with trigram GIN indexes.
-- Covers identity ListUsers (username/email ILIKE) and ListGroups (display_name ILIKE).
-- B-tree indexes cannot help leading-wildcard patterns; pg_trgm can.

-- (R16) Guarded: scim_groups is app-owned (created by identity service scim groups_store),
-- which may not have run before migrations on fresh installs.
DO $$
BEGIN
IF EXISTS (SELECT 1 FROM information_schema.tables
           WHERE table_schema='public' AND table_name='scim_groups') THEN
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX IF NOT EXISTS idx_users_username_trgm
    ON users USING gin (username gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_users_email_trgm
    ON users USING gin (email gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_scim_groups_display_name_trgm
    ON scim_groups USING gin (display_name gin_trgm_ops);
ELSE
    RAISE WARNING 'deploy/migrations/053: scim_groups not present yet (identity service scim groups_store creates it at boot) - skipped';
END IF;
END $$;
