-- Migration 085: client_idp_configs
--
-- Social sign-in connectors an OAuth client (an app) owns. A sign-in that
-- names an app uses the app's entry for a provider when it has one, and the
-- tenant's (tenant_idp_configs, migration 078) otherwise. Nothing moves:
-- every app starts without an entry and keeps signing in as it did.
--
-- Schema matches services/auth/internal/server/social_client_config.go:
--   SELECT config_json, enabled FROM client_idp_configs
--    WHERE tenant_id = $1 AND client_id = $2 AND name = $3

CREATE TABLE IF NOT EXISTS client_idp_configs (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    client_id    VARCHAR(64) NOT NULL,                 -- the app's OAuth client id (gcid_...)
    idp_type     VARCHAR(20) NOT NULL DEFAULT 'oidc',  -- a social provider is always oidc
    name         VARCHAR(100) NOT NULL,                -- provider slug in lower case: google, apple, ...
    config_json  JSONB NOT NULL DEFAULT '{}',          -- the shape tenant_idp_configs.config_json has; secrets are sealed by the identity service
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- One entry per provider per app.
    CONSTRAINT client_idp_configs_tenant_client_name_uk UNIQUE (tenant_id, client_id, name),
    -- The app must exist in this tenant. The database checks what a read of
    -- oauth_clients could not (that table has FORCE ROW LEVEL SECURITY), and
    -- the entries go when the app is deleted.
    CONSTRAINT client_idp_configs_client_fk FOREIGN KEY (tenant_id, client_id)
        REFERENCES oauth_clients (tenant_id, client_id) ON DELETE CASCADE
);

-- (tenant_id, client_id, name) is the unique constraint's own index; the
-- sign-in's lookup by exactly these three columns needs no second one.

COMMENT ON TABLE client_idp_configs IS
    'Social sign-in connectors an OAuth client owns; an entry replaces the tenant''s connector for that provider for that app (docs/design/social-connectors-per-app.md)';
