-- 077: permissions.level — instance vs tenant permission scope.
--
-- pkg/rbac.EnsureSystemPermissions upserts the 80 system permissions with
-- `ON CONFLICT (key)` and stores a `level` ('instance' | 'tenant'); the policy
-- service's permission repository SELECTs the same column. No earlier migration
-- added the column or a unique constraint on `key`, so both code paths fail on
-- a freshly migrated database (42703 undefined_column / 42P10 no unique
-- constraint matching the ON CONFLICT specification).
--
-- The arbiter is `key` alone (not (tenant_id, key)): permission keys are
-- globally unique by convention — the seeded `iam:*` permissions (001 and the
-- policy service seed) and the `resource:action:scope` system permissions never
-- overlap, and 001 seeds every key exactly once. System permissions are owned
-- by the zero tenant; the column defaults to 'tenant' for everything else.

ALTER TABLE permissions
    ADD COLUMN IF NOT EXISTS level VARCHAR(16) NOT NULL DEFAULT 'tenant';

CREATE UNIQUE INDEX IF NOT EXISTS idx_permissions_key_unique
    ON permissions (key);
