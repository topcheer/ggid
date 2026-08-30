-- (#40 R18) Re-own the tenant-blind revocation fn as the bootstrap superuser.
-- Migration 058 creates revoke_auth_refresh_by_hash while running as the
-- app role (ggid, non-BYPASSRLS); under FORCE ROW LEVEL SECURITY a definer
-- owned by the table owner is still row-filtered, so the fn would silently
-- revoke 0 rows (#39). This file runs in the all-in-one migrations step via
-- `su - postgres` (trust socket) AFTER the main chain: idempotent, and it
-- both re-owns the fn and pins EXECUTE to the app role only.
ALTER FUNCTION revoke_auth_refresh_by_hash(TEXT) OWNER TO postgres;
GRANT EXECUTE ON FUNCTION revoke_auth_refresh_by_hash(TEXT) TO ggid;
REVOKE EXECUTE ON FUNCTION revoke_auth_refresh_by_hash(TEXT) FROM PUBLIC;
