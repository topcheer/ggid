-- (#858 R60) tenant_branding: repair the three-way DDL divergence.
--
-- 050 and branding.go's EnsureBrandingTable both create this table WITHOUT
-- css/custom_domain, while ciam_handler.go:264 INSERTs custom_domain and
-- audit's UpsertBranding (memory_map_repo.go:174) INSERTs custom_domain+css
-- - on a migration-first database every one of those writes 42703s.
-- Idempotent ADD COLUMN aligns the storage with both writers.

ALTER TABLE tenant_branding ADD COLUMN IF NOT EXISTS custom_domain TEXT;
ALTER TABLE tenant_branding ADD COLUMN IF NOT EXISTS css TEXT;
