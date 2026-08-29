-- (#21) Link oauth-native refresh tokens to their session so that:
--   (a) a revoked session cannot mint new tokens at refresh time (TOCTOU vs Logout)
--   (b) each refresh rotation persists the CURRENT access-token JTI to
--       sessions.jti, so Logout's JTI blocklist targets the live token
--       instead of the stale login-time JTI.
-- Nullable: legacy rows have no linkage; those refresh flows simply skip
-- the session gate and JTI refresh (fail-open to previous behavior).
ALTER TABLE oidc_refresh_tokens ADD COLUMN IF NOT EXISTS session_id UUID;
