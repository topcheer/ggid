-- 065 (#53 batch-3 part-2): webhook_endpoints gains a tenant_id column so the
-- provisioning-webhooks surface can scope rows per tenant (the table was
-- created tenant-less in 050; the identity handler requires tenant scoping).
-- Old rows keep NULL tenant_id and are naturally filtered out of tenant lists.
ALTER TABLE webhook_endpoints ADD COLUMN IF NOT EXISTS tenant_id UUID;
CREATE INDEX IF NOT EXISTS idx_webhook_endpoints_tenant
    ON webhook_endpoints(tenant_id, created_at DESC);
