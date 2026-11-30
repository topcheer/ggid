-- 081: Task-E — refresh token rotation families (RFC 6749 §10.4)
-- Adds family_id to oidc_refresh_tokens so reuse detection can revoke
-- exactly one token family instead of the client's entire token set.

-- (R16) Guarded: oidc_refresh_tokens is app-owned (created by oauth service EnsureSchema / migration 058),
-- which may not have run before migrations on fresh installs.
DO $$
BEGIN
IF EXISTS (SELECT 1 FROM information_schema.tables
           WHERE table_schema='public' AND table_name='oidc_refresh_tokens') THEN
ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS family_id TEXT;
CREATE INDEX IF NOT EXISTS idx_oidc_refresh_tokens_family ON oidc_refresh_tokens(family_id);

-- Family registry (JSONB, shared with the /token-families API view).
CREATE TABLE IF NOT EXISTS oauth_token_families (
    id         TEXT PRIMARY KEY,
    data       JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ELSE
    RAISE WARNING 'deploy/migrations/044: oidc_refresh_tokens not present yet (oauth service EnsureSchema / migration 058 creates it at boot) - skipped';
END IF;
END $$;
