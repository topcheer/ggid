-- oauth_clients.auth_methods: the sign-in methods the hosted login page offers
-- for a client (password, passkey, sms_otp, email_otp).
--
-- The OAuth service has read and written this column since it started rendering
-- per-client login tabs, but no migration created it. On a database built from
-- these files every client lookup failed with "column auth_methods does not
-- exist", which the service reports as "client not found": no token could be
-- issued, so nobody could sign in. A fresh install and a restore from these
-- files were the only ways to get there; databases repaired by hand already
-- carry the column, and ADD COLUMN IF NOT EXISTS leaves them untouched.
--
-- Existing rows take '{password}', the value the service already stores for a
-- client created without one, so they keep the login tabs they had.

ALTER TABLE oauth_clients
    ADD COLUMN IF NOT EXISTS auth_methods TEXT[] NOT NULL DEFAULT '{password}'::text[];
