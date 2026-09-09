-- 066 (#459/R249): auth_device_trusts schema drift repair.
-- The table was created (EnsureSchema + migration 024) with explicit posture
-- columns but NO `data` / `created_at`, while StoreDeviceTrust/ListDeviceTrusts
-- access it through the JSON-blob API (StoreJSON/GetJSON do
-- INSERT/SELECT ... (id, data, created_at)). Result: every device_trust write
-- AND read failed at the SQL level on PG deployments (column "data" does not
-- exist) - the store only ever "worked" in nil-pool tests.
-- The table is empty in practice (writes always failed), so adding the two
-- JSON-blob columns is a pure repair; the explicit posture columns stay for
-- future relational use.

ALTER TABLE auth_device_trusts
    ADD COLUMN IF NOT EXISTS data JSONB DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ DEFAULT now();
