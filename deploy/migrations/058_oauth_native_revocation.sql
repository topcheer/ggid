-- 058_oauth_native_revocation.sql
-- (#29 Option-B, supersedes the Option-A decision recorded in R13/R14)
--
-- 1. In-repo DDL for oidc_refresh_tokens. The table had NO CREATE TABLE
--    anywhere in the repository (verified R16: migrations, service code and
--    deploy trees all lack it) - live environments carry it from out-of-band
--    creation, and migrations 044/051/052/056 (which ALTER/INDEX it) fail on
--    fresh installs. IF NOT EXISTS keeps existing environments untouched.
CREATE TABLE IF NOT EXISTS oidc_refresh_tokens (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   UUID NOT NULL,
    user_id     UUID NOT NULL,
    client_id   UUID NOT NULL,
    token_hash  TEXT NOT NULL,
    scope       TEXT NOT NULL DEFAULT '',
    expires_at  TIMESTAMPTZ NOT NULL,
    revoked     BOOLEAN NOT NULL DEFAULT FALSE,
    used        BOOLEAN NOT NULL DEFAULT FALSE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    family_id   TEXT,
    session_id  UUID
);
CREATE INDEX IF NOT EXISTS idx_oidc_refresh_tokens_tenant_hash
    ON oidc_refresh_tokens(tenant_id, token_hash);
CREATE INDEX IF NOT EXISTS idx_oidc_refresh_tokens_family
    ON oidc_refresh_tokens(family_id);

-- 2. Tenant-blind revocation escape hatch for the OAuth /revoke endpoint
--    (R16 sa-46 verdict: pre-resolving tenant by hash is impossible under
--    FORCE RLS - chicken-and-egg - so Option A is broken; this single-
--    purpose SECURITY DEFINER function is the sanctioned escape).
--    token_hash is a SHA-256 of a high-entropy random token, so revocation
--    keyed on it alone is safe (the same property the codebase already
--    relies on at token_revocation.go:33 and pg_repo.go:451). SECURITY
--    DEFINER must be owned by a role NOT subject to FORCE RLS: the
--    migration runner (superuser in compose; in production run migrations
--    as the table owner with BYPASSRLS or as superuser). search_path is
--    pinned per DEFINER-function injection hygiene; the body is a single
--    parameterized UPDATE that can only ever revoke.
CREATE OR REPLACE FUNCTION revoke_auth_refresh_by_hash(p_hash TEXT)
RETURNS INTEGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $fn$
DECLARE
    n INTEGER;
BEGIN
    UPDATE refresh_tokens
       SET revoked_at = NOW()
     WHERE token_hash = p_hash AND revoked_at IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END
$fn$;
COMMENT ON FUNCTION revoke_auth_refresh_by_hash(TEXT) IS
    '(#29 Option-B) tenant-blind revocation keyed on high-entropy token hash; SECURITY DEFINER required because refresh_tokens is RLS-FORCED and /revoke has no tenant context';

-- 3. (#39 R17) Definer-owner hardening. SECURITY DEFINER switches to the fn
--    OWNER; if the migration runner is the (non-superuser, non-BYPASSRLS)
--    table owner - the all-in-one topology runs migrations as role ggid -
--    FORCE ROW LEVEL SECURITY still applies to that owner and the UPDATE
--    matches zero rows. When the runner IS a superuser, transfer ownership
--    to it explicitly and restrict EXECUTE (default is PUBLIC). All-in-one
--    additionally re-applies the transfer as the bootstrap superuser in its
--    migrations step (supervisord.conf).
DO $$
DECLARE
    runner TEXT := current_user;
    rol_super BOOLEAN;
    rol_bypass BOOLEAN;
BEGIN
    SELECT rolsuper, rolbypassrls INTO rol_super, rol_bypass
    FROM pg_roles WHERE rolname = runner;
    IF rol_super THEN
        EXECUTE format('ALTER FUNCTION revoke_auth_refresh_by_hash(TEXT) OWNER TO %I', runner);
        REVOKE EXECUTE ON FUNCTION revoke_auth_refresh_by_hash(TEXT) FROM PUBLIC;
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ggid') THEN
            GRANT EXECUTE ON FUNCTION revoke_auth_refresh_by_hash(TEXT) TO ggid;
        ELSE
            RAISE WARNING '058: no ggid app role found - EXECUTE limited to %; grant your app role explicitly', runner;
        END IF;
    ELSIF NOT rol_bypass THEN
        RAISE WARNING '058: fn owner is non-superuser/non-BYPASSRLS role % - under enforced RLS the SECURITY DEFINER body is still row-filtered (all-in-one topology); the all-in-one migrations step re-owns this fn as the bootstrap superuser, other topologies should run migrations as superuser', runner;
    END IF;
END $$;
