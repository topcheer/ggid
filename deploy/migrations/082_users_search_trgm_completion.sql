-- (#753 R494) Complete the trigram coverage for the four-column ListUsers
-- search disjunction introduced in #503 R291 (username/email/display_name/
-- phone ILIKE). 053 indexed only username/email; an OR disjunction where
-- any arm lacks an index cannot form a BitmapOr, so R291 silently reverted
-- every admin search to a sequential scan over tenant rows.
--
-- users is migration-owned (deploy/migrations/001_all_up.sql), so these are
-- created UNCONDITIONALLY, mirroring the 053 users indexes (#98 R43 lesson:
-- guarded index creation is silently lost on fresh installs).

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX IF NOT EXISTS idx_users_display_name_trgm
    ON users USING gin (display_name gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_users_phone_trgm
    ON users USING gin (phone gin_trgm_ops);
