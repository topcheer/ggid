-- (#766 R499) compliance_schedules had no tenant column at all: the CRUD
-- handler listed the GLOBAL table and deleted/fetched by bare id, so any
-- tenant's admin could read or delete another tenant's compliance schedule
-- (cross-tenant BOLA). Backfill single-tenant and scope every row.
--
-- Note: 050 created this table with a UUID/framework/control shape; the
-- live CRUD handler uses (id TEXT PK, data JSONB) and self-heals the table
-- when missing. Reconcile both shapes defensively (idempotent) so either
-- lineage ends up with the columns this migration and the handler need.

ALTER TABLE compliance_schedules ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000';
ALTER TABLE compliance_schedules ADD COLUMN IF NOT EXISTS data JSONB NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS idx_compliance_schedules_tenant ON compliance_schedules (tenant_id);
