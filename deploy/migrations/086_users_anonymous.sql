-- Migration 086: anonymous device users
--
-- An app on a device where nobody has signed in yet can ask the auth service
-- for a session without credentials: POST /api/v1/auth/anonymous (header
-- X-Tenant-ID, body device_id / platform / client_id) finds or creates the
-- tenant's anonymous user for that device and answers with tokens. The row is
-- an ordinary user - its id is the `sub` of every token - with two marks:
--
--   is_anonymous         TRUE until the person signs in with a provider and
--                        the account is adopted (action=adopt at
--                        /api/v1/auth/social/provision); FALSE for everyone else.
--   anonymous_device_id  the device the account was made for. One anonymous
--                        user per (tenant, device) among anonymous users; the
--                        value is kept after adoption.
--
-- Such a user has no address. users.email is NOT NULL, so it is ''. Address
-- uniqueness (tenant_id, email) was a table constraint that read '' as a
-- taken address, so a tenant could have had at most one anonymous user. It
-- becomes a partial unique index that ignores the empty address; every other
-- address keeps exactly the uniqueness it had.
--
-- users is migration-owned (001_all_up.sql): ADD COLUMN IF NOT EXISTS leaves
-- a database that already carries the columns untouched, and the indexes are
-- created unconditionally (guarded index creation is silently lost on fresh
-- installs - #98 R43).

ALTER TABLE users
    ADD COLUMN IF NOT EXISTS is_anonymous        BOOLEAN      NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS anonymous_device_id VARCHAR(128);

CREATE UNIQUE INDEX IF NOT EXISTS users_tenant_anonymous_device_uk
    ON users (tenant_id, anonymous_device_id)
    WHERE is_anonymous;

ALTER TABLE users DROP CONSTRAINT IF EXISTS users_tenant_email_uk;

CREATE UNIQUE INDEX IF NOT EXISTS users_tenant_email_uk
    ON users (tenant_id, email)
    WHERE email <> '';
