-- (#21) Link oauth-native refresh tokens to their session so that:
--   (a) a revoked session cannot mint new tokens at refresh time (TOCTOU vs Logout)
--   (b) each refresh rotation persists the CURRENT access-token JTI to
--       sessions.jti, so Logout's JTI blocklist targets the live token
--       instead of the stale login-time JTI.
-- Nullable: legacy rows have no linkage; those refresh flows simply skip
-- the session gate and JTI refresh (fail-open to previous behavior).
-- (R16) Guarded: oidc_refresh_tokens is app-owned (created by oauth service / migration 058),
-- which may not have run before migrations on fresh installs.
DO $$
BEGIN
IF EXISTS (SELECT 1 FROM information_schema.tables
           WHERE table_schema='public' AND table_name='oidc_refresh_tokens') THEN
ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS session_id UUID;
ELSE
    RAISE WARNING 'deploy/migrations/056: oidc_refresh_tokens not present yet (oauth service / migration 058 creates it at boot) - skipped';
END IF;
END $$;
