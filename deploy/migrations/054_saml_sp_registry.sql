-- 054: SAML Service Provider registry (issue #2)
-- Registers trusted Service Providers that may receive IdP-signed SAML
-- assertions. The /saml/idp/sso handler validates every AuthnRequest's
-- entityID + ACS URL pair against this allowlist and fails closed.
-- Register an SP with:
--   INSERT INTO saml_service_providers (tenant_id, entity_id, acs_url, name)
--   VALUES (NULL, 'https://sp.example.com/metadata', 'https://sp.example.com/acs', 'Example SP');
-- tenant_id NULL = platform-wide SP.

CREATE TABLE IF NOT EXISTS saml_service_providers (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID,
    entity_id TEXT NOT NULL,
    acs_url TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT saml_sp_entity_acs_key UNIQUE (entity_id, acs_url)
);

CREATE INDEX IF NOT EXISTS idx_saml_sp_entity_id ON saml_service_providers(entity_id);
CREATE INDEX IF NOT EXISTS idx_saml_sp_tenant_id ON saml_service_providers(tenant_id);
