-- 059_mfa_last_used_code.sql
-- (#81 R37) TOTP replay protection was dead in production: the wired repo
-- never read or wrote last_used_code (no such column existed anywhere in
-- the schema), so mfa_service's in-memory replay check compared against ""
-- forever. This column backs the atomic ConsumeTOTPCode compare-and-set
-- (UPDATE ... WHERE last_used_code IS DISTINCT FROM $code).
ALTER TABLE mfa_devices ADD COLUMN IF NOT EXISTS last_used_code TEXT;
