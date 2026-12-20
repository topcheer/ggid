-- 086: refresh replay grace - one bounded exception to the reuse response.
--
-- A rotation now records WHEN it consumed a refresh token (used_at), and the
-- service records WHEN it accepted the one permitted replay of it
-- (replayed_at). Only the rotation's consume writes used_at: a token that was
-- revoked another way (RFC 7009 on logout, a family sweep) keeps NULL there
-- and is never granted a replay. Rows consumed before this migration keep
-- NULL as well and get no grace. The oauth service adds the same two columns
-- at boot.

-- (R16) Guarded: oidc_refresh_tokens is app-owned (created by migration 058),
-- which may not have run before migrations on fresh installs.
DO $$
BEGIN
IF EXISTS (SELECT 1 FROM information_schema.tables
           WHERE table_schema='public' AND table_name='oidc_refresh_tokens') THEN
ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS used_at TIMESTAMPTZ;
ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS replayed_at TIMESTAMPTZ;
ELSE
    RAISE WARNING 'deploy/migrations/086: oidc_refresh_tokens not present yet (migration 058 creates it) - skipped';
END IF;
END $$;
