-- 063_totp_last_used_step.sql
-- (#297 R121) the replay-protection CAS was a single VALUE slot
-- (last_used_code string, IS DISTINCT FROM $code): once a newer code
-- overwrote the slot the older CONSUMED code replayed successfully
-- within the Skew=1 window (RFC 6238 sec 5.2 requires a monotonic
-- last_used_step compare-and-set). This column backs the corrected
-- UPDATE ... WHERE last_used_step < $step.
ALTER TABLE mfa_devices ADD COLUMN IF NOT EXISTS last_used_step BIGINT NOT NULL DEFAULT 0;
