-- 072 (#58 R31): webhook_deliveries shape completion.
-- Migration truth (024/028) created the table typed (tenant_id, webhook_id,
-- error), but two coexisting access shapes were never reconciled:
--  (1) the generic memMapRepo2 JSON path (delivery-status / retry handlers)
--      reads/writes (id, data, created_at) — in PG mode both statements fail
--      with 'column data does not exist', so delivery-status 500s on every
--      call and retry persists nothing (retried_count lies): the feature is
--      silently dead in PG mode rather than slow;
--  (2) the webhook engine (dormant: never assembled in cmd/main) persists
--      next_retry_at / delivered_at, which 024/028 never created — its
--      EnsureSchema CREATE IF NOT EXISTS silently no-ops on
--      migration-created tables, so the drift could never self-correct.
ALTER TABLE webhook_deliveries ADD COLUMN IF NOT EXISTS data JSONB;
ALTER TABLE webhook_deliveries ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ;
ALTER TABLE webhook_deliveries ADD COLUMN IF NOT EXISTS delivered_at TIMESTAMPTZ;
