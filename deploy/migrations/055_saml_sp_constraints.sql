-- 055: SAML SP registry CHECK constraints (issue #6)
-- The saml_service_providers table (054) has no Go INSERT path - registration
-- is DBA-only SQL - so the schema is the only guardrail. Enforce:
--   * acs_url must be https (signed assertions are POSTed there)
--   * length caps matching validateSPRegistration (1024 / 2048)
--   * status enum

ALTER TABLE saml_service_providers
    DROP CONSTRAINT IF EXISTS saml_sp_acs_https;
ALTER TABLE saml_service_providers
    ADD CONSTRAINT saml_sp_acs_https CHECK (acs_url ~ '^https://');

ALTER TABLE saml_service_providers
    DROP CONSTRAINT IF EXISTS saml_sp_entity_len;
ALTER TABLE saml_service_providers
    ADD CONSTRAINT saml_sp_entity_len CHECK (char_length(entity_id) <= 1024);

ALTER TABLE saml_service_providers
    DROP CONSTRAINT IF EXISTS saml_sp_acs_len;
ALTER TABLE saml_service_providers
    ADD CONSTRAINT saml_sp_acs_len CHECK (char_length(acs_url) <= 2048);

ALTER TABLE saml_service_providers
    DROP CONSTRAINT IF EXISTS saml_sp_status;
ALTER TABLE saml_service_providers
    ADD CONSTRAINT saml_sp_status CHECK (status IN ('active', 'disabled'));

-- Tenant ID format validation companion (issue #6): gateway fallback tenant
-- handlers now validate tenantIDStr as UUID or slug before DB work.
