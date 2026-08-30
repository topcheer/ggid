-- Add composite index for OAuth refresh token lookup by tenant_id + token_hash.
-- Without this index, the query in pg_repo.go (GetRefreshToken) does a full table scan.

-- (R16) Guarded: oidc_refresh_tokens is app-owned (created by oauth service / migration 058),
-- which may not have run before migrations on fresh installs.
DO $$
BEGIN
IF EXISTS (SELECT 1 FROM information_schema.tables
           WHERE table_schema='public' AND table_name='oidc_refresh_tokens') THEN
CREATE INDEX IF NOT EXISTS idx_oidc_refresh_tokens_tenant_hash
    ON oidc_refresh_tokens(tenant_id, token_hash)
    WHERE revoked = false;
ELSE
    RAISE WARNING 'deploy/migrations/051: oidc_refresh_tokens not present yet (oauth service / migration 058 creates it at boot) - skipped';
END IF;
END $$;
