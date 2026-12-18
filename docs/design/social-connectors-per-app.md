# Social connectors per app

Status: implemented on 2026-12-18 (r275). Owner's request: "扩展功能到每个 app 都可以自定义 social connector, 兼容现在租户模式, 不要影响现有已经接入 app".

An app is an OAuth client (`oauth_clients.client_id`, the `gcid_...` an app sends as
`client_id`). A social connector is one provider's sign-in settings for one owner:
today the owner is always the tenant (`tenant_idp_configs`, one row per provider per
tenant). With this change an app can own connectors of its own.

## 1. The rule

> For a sign-in that names an app, a connector **the app owns** for that provider
> replaces the tenant's. An app that owns none for that provider uses the tenant's,
> exactly as before. An app's entry that is switched off means the provider is not
> offered to that app.

Three cases, for provider P, tenant T, app A:

| App A's own entry for P | What A uses |
|---|---|
| none | the tenant's connector for P, as before |
| present, enabled | that one; the tenant's is not consulted |
| present, switched off | nothing: P is not offered to A and a sign-in with P is refused |

"None" is the only case that falls back. A broken entry (invalid JSON, a secret that
cannot be unsealed, incomplete credentials) is an error for that sign-in and is logged;
it does not fall back, because signing in through other credentials than the ones the
administrator chose for the app is worse than failing.

A sign-in that names no app (the legacy flow that returns the token in the fragment)
has nothing to resolve per app and uses the tenant's connector, as before.

## 2. What was there before (facts the design keeps)

- Storage is per tenant: `tenant_idp_configs` has `UNIQUE (tenant_id, name)`; migration 078.
- `services/auth/internal/server/social_handler.go`: `loadSocialConfig(tenantID, provider)`
  is read at four places - sign-in start, callback (`social_native.go`), native sign-in,
  and the proof for deleting an account with Apple (`account_deletion_proof.go`).
- The state of a sign-in (`socialState`) carries the tenant, the provider and the
  authorize parameters, which include the OAuth `client_id` when there is one.
- `native_apps` is already per app: a map of OAuth client id to the provider's client
  (with Apple, the app's App ID) inside the tenant's Apple connector.
- `account_linking_prompt` is per connector, and so per tenant today.
- The listing `GET /api/v1/auth/social/connectors` merges the static registry with the
  tenant's enabled rows and answers `native` for the one client the request names.
- An identity is matched by `(provider, external_id)` in `user_external_identities`
  (`resolveSocialUser`), then by a verified address. It does not depend on the connector.
- The tenant's connectors are managed by the identity service at
  `/api/v1/tenants/{id}/idp-config` (`services/identity/internal/idpconfig`,
  `services/identity/internal/server/idp_config.go`): secrets in `config_json` are sealed
  at rest, never returned, and may be kept across an update with the `__GGID_KEEP__`
  sentinel.

## 3. Data model

A new table, and nothing else changes in the schema:

```sql
CREATE TABLE IF NOT EXISTS client_idp_configs (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    client_id    VARCHAR(64) NOT NULL,
    idp_type     VARCHAR(20) NOT NULL DEFAULT 'oidc',
    name         VARCHAR(100) NOT NULL,
    config_json  JSONB NOT NULL DEFAULT '{}',
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT client_idp_configs_tenant_client_name_uk UNIQUE (tenant_id, client_id, name),
    CONSTRAINT client_idp_configs_client_fk FOREIGN KEY (tenant_id, client_id)
        REFERENCES oauth_clients (tenant_id, client_id) ON DELETE CASCADE
);
```

- `client_id` is the app's public identifier, the string a sign-in sends. The lookup at
  sign-in is one row by `(tenant_id, client_id, name)`: no join, nothing under row-level
  security (`oauth_clients` has `FORCE ROW LEVEL SECURITY`; a join from a session without
  the tenant setting would see no row and silently answer "no entry").
- The two-column foreign key does what a read of `oauth_clients` would otherwise be for:
  the database refuses an entry for a client that does not exist in that tenant, and
  takes the entries with it when the client is deleted. Referential checks are not
  subject to row-level security.
- `name` is the provider slug, stored in lower case (`google`, `github`, `apple`, ...).
  `config_json` has exactly the shape the tenant's connector has (`socialLoginConfig`):
  `client_id`, `client_secret`, `redirect_uri`, `team_id`, `key_id`, `private_key`,
  `account_linking_prompt`, `native_apps`.
- `idp_type` is `oidc` for every row: an app-level connector is a social provider. SAML
  and LDAP entries are refused, they have no reader.
- No row-level security on the table, as on its sibling `tenant_idp_configs`: access is
  authorised in the service (the caller's tenant must be the row's tenant), and secrets
  are sealed at rest with the same code (`idpconfig.SealConfigJSON`).
- Migration `085_client_idp_configs.sql`: idempotent statements, replayed by
  `deploy/migrate.sh` like every other numbered file (the tenant's table came in
  the same way, with 078).

Why not a column on `tenant_idp_configs`: every reader of that table would have to learn
to tell the two kinds apart, the unique constraint would change, and one missed read
would change what an app already integrated signs in with. A separate table leaves every
existing statement as it is.

## 4. Management API

Identity service, the same authorisation as the tenant's (`tenant:admin`, or
`platform:admin` for any tenant; the caller's tenant must be the path's tenant):

```
GET    /api/v1/tenants/{tenantId}/clients/{clientId}/idp-config             list the app's entries
POST   /api/v1/tenants/{tenantId}/clients/{clientId}/idp-config             create
GET    /api/v1/tenants/{tenantId}/clients/{clientId}/idp-config/{configId}  read one
PUT    /api/v1/tenants/{tenantId}/clients/{clientId}/idp-config/{configId}  update
DELETE /api/v1/tenants/{tenantId}/clients/{clientId}/idp-config/{configId}  delete: the app inherits again
```

- `{clientId}` is the public identifier (`gcid_...`). An unknown client, or one of
  another tenant, is 404 (`client not found in this tenant`).
- The body is the tenant API's body: `idp_type` (optional, `oidc`), `name` (the
  provider), `config_json` (an object), `enabled`. One entry per provider per app: a
  second one is 409. The pair `(tenant_id, client_id)` has its own foreign key to
  `oauth_clients`, so the database refuses an entry for an app the tenant does not
  have and removes the app's entries with the app. (An app's `client_id` is unique
  across all tenants, so an app is in practice identified by it alone; every lookup
  still carries the tenant, and the key binds the two.)
- The answer is the tenant API's answer plus `client_id`. Secrets are never in it
  (`has_secrets`, `secrets_stored`); `__GGID_KEEP__` keeps a stored secret on update; an
  update without `config_json` keeps the whole stored config, which is what switching an
  entry on or off uses.
- Code: `services/identity/internal/idpconfig/client.go` (store, memory store, service)
  and `services/identity/internal/server/client_idp_config.go` (handlers). The tenant's
  files are not changed, apart from one field and one dispatch line.

## 5. Sign-in

`services/auth/internal/server/social_client_config.go` holds the two new pieces:

- `loadClientSocialConfig(tenantID, clientID, provider)` reads the app's entry and
  reports whether there is one.
- `resolveSocialConfig(tenantID, clientID, provider)` applies the rule of section 1 and
  says which level it resolved to (`tenant` or `client`).

Where it is used:

| Place | App named by | Behaviour |
|---|---|---|
| sign-in start | `client_id` of the request | resolves; OAuth mode remembers the level in the state |
| callback | the state | loads the level the start recorded. An app's entry deleted in between is "not configured", not a switch to the tenant's credentials: the code was issued for the other client |
| native sign-in | `client_id` (required there) | resolves; `native_apps` is read from the connector that won |
| deleting an account with Apple | `client_id` of the proof | resolves, so the revocation is signed by the key of the connector the app signs in with |

The tests' seam `socialConfigLoader` (tenant level) is untouched and keeps meaning the
same; a second seam `clientSocialConfigLoader` is added for the app level, and is nil in
production.

## 6. Listing

`GET /api/v1/auth/social/connectors?client_id=...` answers, per provider, the connector
the app would use: its own entry when it has one, else the tenant's. An app's entry that
is switched off removes the provider from the app's list. Every row gains
`"scope": "client" | "tenant" | "static"` (the last for a connector registered in the
environment). Without `client_id` the answer is what it was, every scope being `tenant`
or `static`.

## 7. Apps already integrated

Nothing changes for them, and each line below says how that is guaranteed:

1. **No data moves.** Migration 085 creates an empty table. Every existing app owns no
   entry, so every existing sign-in is in the first row of the table in section 1.
2. **No existing statement changes.** `tenant_idp_configs` is read and written by the
   code that read and wrote it before. The new table has its own store and its own
   queries.
3. **The tenant-level path is the same code.** With no entry for the app,
   `resolveSocialConfig` returns what `loadSocialConfig` returned before, through the
   same function. The unit tests of the tenant path run unchanged (they inject
   `socialConfigLoader`).
4. **Existing APIs are unchanged.** The tenant's management API, the sign-in endpoints,
   the native endpoint and the deletion proof keep their paths, parameters and answers.
   The listing gains one field.
5. **A config removed in the middle of a sign-in** fails as before ("not configured").
6. **Identities and accounts are not touched.** Matching stays by provider and subject.

## 8. Console

The OAuth client's page (`console/src/app/oauth-clients/[id]`) gains a section
"Social connectors" (`client-connectors.tsx`), built on the tenant page's
provider forms (`SocialQuickSetup`): the component takes an optional
`appClientId` and then reads and writes the entries of that app instead of the
tenant's, with the tenant's list handed along so that a provider the app takes
from the tenant is marked "Tenant settings". One tile per provider says
"Enabled", "Off for this app", "Tenant settings" or "Not configured"; the
dialog takes the provider's Client ID and secret (for Apple the Services ID and
the signed client secret), and for an entry the app already owns offers
"Switch off for this app" and "Remove - use the tenant connector". Without an
`appClientId` the tenant's page renders exactly what it did.

at runtime); the dialog's texts are the component's existing English ones.

The page is reached from the applications list: the shield button on an app's row
(in both layouts) opens it. Until r276 that page could not be opened, and nothing
linked to it: it read its route parameter off the page's `params` prop, a promise
since the move to Next.js 16, so its own guard saw no id and sent every visit
back to the list. It reads the parameter with `useParams()` now, as the other
dynamic pages do. Found in production while verifying r275: the page bounced
back instead of showing the section.

## 9. Rollout, rollback

1. Migration 085 in production first: additive, idempotent, read by nobody yet.
2. Identity (the management API), then auth (sign-in and listing), then the console.
   The console image is built with `--build-arg
   GATEWAY_URL=http://ggid-ggid-gateway:8080`: the address is baked into the
   Next.js configuration, the Dockerfile's default is the compose service's
   name, and with it the pod never passes its startup probe (it proxies
   `/healthz` to the gateway).
   Each is a rolling update with the old pod serving until the new one is ready.
3. Rollback is the previous images, in any order; the table stays and is harmless.

Verified on production before it is called done: the listing for an existing app is
byte-identical to before apart from the added `scope`; an existing app's sign-in start
still redirects to the same provider with the same client id; an app given an entry of
its own is answered that entry by the listing and redirected with its credentials; the
entry switched off removes the provider for that app only; the entry deleted restores
the inherited answer; other apps are unchanged throughout. The app used for that is
created for the check and removed with its entries afterwards.

## 10. Limits, for the owner to decide

- An app's connector holds one provider's settings. "Several Apple apps under one
  connector" stays what it is: the tenant's connector and its `native_apps`.
- The console form of an app's entry covers the Client ID and the secret, as the
  tenant page's quick setup does. `native_apps`, `team_id`, `key_id`, `private_key`
  and `account_linking_prompt` of an app's Apple entry are set through the API, as
  the tenant's `native_apps` is today.
216	- A provider switched off for an app is still listed for every other app and for the
217	  tenant's login page.
218	- The hosted login page of the OAuth service does not offer social buttons at all; apps
219	  ask the listing (the console's login page and the SDKs do). Nothing to change there.

221	## 11. How it was verified

223	- Unit and handler tests with in-memory seams: the rule and each place it is applied
224	  (`services/auth/.../social_client_config_test.go`), the store, the service and the
225	  management handlers of `services/identity` (`idpconfig/client_test.go`,
226	  `server/client_idp_config_test.go`). Every existing social test runs unchanged.
227	- On a real PostgreSQL built from `deploy/migrations` (16, all 85 migrations): the
228	  store against the real foreign key, unique constraint and cascade; the listing query
229	  with app entries, tenant entries and one switched off, and without an app named
230	  row for row the previous query's answer.
230	- End to end on the built identity, auth and gateway behind the gateway's own JWT
231	  verification and internal authentication: `e2e-connectors-per-app.sh` at the root of
232	  the repository (39 checks: creation, refusal of an unknown app, of a second entry
233	  and of another tenant's administrator, the listing's scope per app, the sign-in
234	  start redirected with the credentials of each app, switched off, switched on,
235	  removed, the secret sealed at rest, the cascade on the app's deletion).
