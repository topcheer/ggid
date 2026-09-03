-- (#253 R102) Expression indexes for the case-insensitive lookups introduced
-- by #250 (R100): lower(identifier)/lower(email)/lower(username) equality
-- cannot use ANY raw-column index (uq_credentials_tenant_identifier_type,
-- users_tenant_email_uk, trgm GINs) - the planner matched none of them, so
-- FindByIDentifier (unauthenticated login / forgot-password / SMS-OTP) and
-- GetUserByEmail (JIT on every external IdP login, social merge) filter-
-- scanned the tenant's rows per request.
--
-- Additive NON-UNIQUE indexes only: the UNIQUE lower(email) index stays
-- deferred until legacy mixed-case duplicate cleanup (R100 ledger).
-- users and credentials are migration-owned (001_all_up.sql), so these run
-- unconditionally - same reasoning as 053.

-- NOTE: intentionally NOT partial (no deleted_at IS NULL predicate) - the
-- credential lookup arms carry no deleted_at predicate, and a partial index
-- would be unusable for them.
CREATE INDEX IF NOT EXISTS idx_users_tenant_lower_email
    ON users (tenant_id, lower(email));

CREATE INDEX IF NOT EXISTS idx_users_tenant_lower_username
    ON users (tenant_id, lower(username));

CREATE INDEX IF NOT EXISTS idx_credentials_tenant_lower_identifier
    ON credentials (tenant_id, lower(identifier))
    WHERE type = 'password';
