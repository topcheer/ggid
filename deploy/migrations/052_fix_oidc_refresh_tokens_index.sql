-- Fix the partial index from 051: its WHERE revoked = false predicate cannot be
-- used by GetRefreshToken, which queries (tenant_id, token_hash) without a
-- revoked filter — PostgreSQL only uses a partial index when the query implies
-- the predicate. Recreate as a plain composite index (R135 P2-1).

-- (R16) Guarded: oidc_refresh_tokens is app-owned (created by oauth service / migration 058),
-- which may not have run before migrations on fresh installs.
DO $$
BEGIN
IF EXISTS (SELECT 1 FROM information_schema.tables
           WHERE table_schema='public' AND table_name='oidc_refresh_tokens') THEN
DROP INDEX IF EXISTS idx_oidc_refresh_tokens_tenant_hash;

CREATE INDEX IF NOT EXISTS idx_oidc_refresh_tokens_tenant_hash
    ON oidc_refresh_tokens(tenant_id, token_hash);
ELSE
    RAISE WARNING 'deploy/migrations/052: oidc_refresh_tokens not present yet (oauth service / migration 058 creates it at boot) - skipped';
END IF;
END $$;
