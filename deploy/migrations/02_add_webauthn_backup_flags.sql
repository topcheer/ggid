-- WA-1: Add WebAuthn backup_eligible, backup_state, user_verified, attestation_type, aaguid columns
-- These fields are derived from the authenticator data flags during registration.

-- (R16) Guarded: webauthn_credentials is created by 05_webauthn_credentials.sql,
-- which sorts AFTER this file - on fresh installs the table does not exist
-- yet here. 05_ re-applies these idempotent ALTERs at its end so fresh
-- chains converge; this file keeps them for already-initialized environments.
DO $$
BEGIN
IF EXISTS (SELECT 1 FROM information_schema.tables
           WHERE table_schema='public' AND table_name='webauthn_credentials') THEN
ALTER TABLE webauthn_credentials ADD COLUMN IF NOT EXISTS backup_eligible BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE webauthn_credentials ADD COLUMN IF NOT EXISTS backup_state BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE webauthn_credentials ADD COLUMN IF NOT EXISTS user_verified BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE webauthn_credentials ADD COLUMN IF NOT EXISTS attestation_type VARCHAR(64) NOT NULL DEFAULT 'none';
ALTER TABLE webauthn_credentials ADD COLUMN IF NOT EXISTS aaguid BYTEA;
ELSE
    RAISE WARNING '02: webauthn_credentials not present yet (created by 05_) - ALTERs re-applied there on fresh chains';
END IF;
END $$;
