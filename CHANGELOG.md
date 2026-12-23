# Changelog

All notable changes to GGID are documented here.
The format is based on [Conventional Commits](https://conventionalcommits.org).

## [Unreleased]

### Social Login
- feat(social): an app can own its social connectors. Until now the connectors were the tenant's and every app of the tenant signed in with them, so two apps that needed different credentials for one provider (two Google projects, two Apple developer teams) could not both be served. A sign-in that names an app (the OAuth `client_id`) now uses the connector the app owns for the provider when it has one, and the tenant's for every other provider; an app that owns nothing behaves exactly as before, and nothing set for one app changes another, which the layout guarantees: the app's entries live in their own table (`client_idp_configs`, migration 085), keyed by app and bound to it by a foreign key that also removes them with the app, and the tenant's table and every path that reads it are untouched. An entry an app switched off takes the provider off that app's list and is answered "switched off for this app" at the sign-in start, never fallen back to other credentials; the sign-in keeps the level it started with through the callback. The rule is applied where a connector is resolved: the sign-in start, the callback, the native sign-in and the Apple proof of an account deletion. `GET /api/v1/auth/social/connectors?client_id=...` answers, per provider, the connector the app would use, each with `"scope": "client" | "tenant" | "static"`. The management API is the tenant's with the app in the path: `/api/v1/tenants/{tenantId}/clients/{clientId}/idp-config` (list, create, read, update, delete; one entry per provider per app; secrets sealed by the identity service and never answered; an update without `config_json` only moves the switch). The console's app page gains a *Social connectors* section built on the tenant page's provider forms, with switch-off and remove. Regression: the store and management tests of `services/identity` (unit and on a real database), `social_client_config_test.go` and `social_client_config_db_test.go` of `services/auth`, and an end-to-end run of the three services behind the gateway (39 checks). Design: `docs/design/social-connectors-per-app.md`.
- fix(console): an app's page in the console opens again, and can be reached. `OAuth Clients → the shield button on an app's row` is where an app's social connectors are managed, and since the move to Next.js 16 that page sent every visit back to the list: it read its route parameter off the page's `params` prop, a promise there, so its own guard saw no id. Nothing in the console linked to the page either, which is why it went unnoticed; found in production while verifying connectors per app, when the page bounced back instead of showing the section. The page reads the parameter with `useParams()`, as the other dynamic pages do, and the list has the button in both of its layouts.
- fix(console): the shield button opens an app's page by the app's `client_id`, which is what the app endpoint reads (the row's id was answered 404), and the page's *Social connectors* section names the signed-in tenant even when the console was not reloaded after the sign-in. The console's API layer fixes its tenant when it loads, which on a sign-in without a reload is before the tenant is known, so the section asked the default tenant and showed every provider as not configured. Found in a real browser against the production gateway.

### Observability
- feat(gateway): the gateway keeps every request in a file for thirty days. The container's standard output is rotated away within hours, so there was nothing to look back at after an incident. `GATEWAY_ACCESS_LOG` names the file; it is started anew every day and when it grows past 100 MB, rolled files are gzipped and deleted after `GATEWAY_ACCESS_LOG_MAX_AGE_DAYS` (30). A record carries the client address as the trusted-proxy rule sees it, the forwarding and scheme headers, host, protocol, request and response sizes and types, User-Agent, Accept, Origin, the referring page without its query, the trace id, tenant and user, and the query with the values of secret-looking parameters replaced; `Authorization`, `Cookie` and the body are never written. The Helm chart gains `gateway.accessLog.enabled`, a `5Gi` claim mounted at `/var/log/ggid`.

### Security & Compliance
- fix(social): Sign in with Apple reads `email_verified` and `is_private_email` as the booleans Apple's ID tokens carry. Apple documents both as "string or bool" and the connector typed them as strings, so a real ID token failed to parse after Apple had already accepted the code exchange, and the native sign-in answered 502 `upstream_error` (seen in production on the first sign-in from an iPhone; the local run's Apple stand-in emitted the string form, which is why nothing caught it). Both shapes are read now. A claim that is missing or null is false, and so is a value of any other shape: an address nobody vouched for is not a verified one. The stand-in emits booleans. Regression: `TestAppleProfile_FlagShapes`, `TestVerifyAppleIDToken_BooleanFlags`, `TestAppleNativeCode_BooleanFlagsAsAppleSendsThem`. The sample those read is the whole shape of an ID token with its values redacted (`appleTokenShape`), held by `TestVerifyAppleIDToken_FullTokenShape` and `TestAppleNativeCode_FullTokenShape`, so a claim that arrives in a shape nobody typed fails by name instead of as a 502.
- fix(auth): a deleted account can no longer sign in with a passkey. A passkey is kept in its own table, to which nothing cascades, and account deletion left it there, while the passkey sign-in asked nothing about the account: whoever deleted an account and then used its passkey on the same tenant was signed straight back in, with a ticket (seen on the local run, with a real attestation and a real assertion). Deletion now removes the account's passkeys with its other credentials, and the passkey sign-in asks the rule the password sign-in applies - only an active account signs in - so a passkey left behind by an account deleted before this change does not sign in either. The answer is the password sign-in's own: 401, with no reason. Regression: `TestADeletedAccountsPasskeyDoesNotSignInAgain` (a real passkey on a real database: registered, signed in, the account deletes itself, and the passkey is refused with its row gone and with its row put back) and `TestPasskeySignInAsksTheAccountRule`.
- fix(auth): a deleted account gives up its email address and username, so the same person can sign up again. The row is soft-deleted and kept both - each is unique in a tenant - so after deleting an account, creating one with the same address was refused with `email_taken` through every provider (seen on the local end-to-end run with the same Apple Account: `account_choice` again, `create` refused), and behind it the address row in `user_emails` and the credential identifier under the username would have refused the same thing next. Deletion now removes the account's address rows and replaces its address, username and credential identifiers with a placeholder that names the account's own id (an undeliverable address: `.invalid` is reserved for that, RFC 2606). What is made afterwards is a new account with a new subject; nothing of the deleted one returns with it, and an account an admin restores comes back under the placeholder, not under its former address and name. Accounts deleted before this change keep the address and the name they had. Regression: `TestAccountDeletionStatementsRunOnADatabase` (the statements on a real database, each of the four keys proven to refuse the new account when it is not released), and the live `NativeAppleEndToEndTests` with `GGID_E2E_APPLE_AGAIN_CODE`
- fix(auth): a deleted account can no longer sign in through a social sign-in. The identity lookup and the match by verified address ignored `deleted_at`, and account deletion left the identity link in place, so whoever deleted an account and tapped "Sign in with Apple" again was signed straight back into it (seen on the local end-to-end run). Both lookups now exclude deleted accounts, deletion removes the account's sign-in identities with its other credentials, and a link left behind by an account deleted before this moves to the account that identity creates next. The deleted account's address stayed on record at that point, as its other profile fields did, so creating a new account with that address was still refused with `email_taken`; the owner's decision on that is the entry above.
- fix(social): the native sign-in read the app's `user` object with the form_post parser (`name.firstName`), while the SDK sends the contract's `first_name` / `last_name`; the first authorization's name was dropped. The connector reads the contract's shape alone.
- fix(sdk/swift): a Sign in with Apple completed through the consent step stored a session without its `signInProvider`, so an app could no longer tell an Apple account from a password one (it is what the deletion entry points go by). The approval carries the provider.
- feat(auth,sdk/swift): Sign in with Apple from the platform's own sheet. The browser flow sends the person to Apple's page and depends on its form_post callback, which for a mainland-China Apple Account stopped at Apple's "create an account" step before any request reached the service. An app now asks `ASAuthorizationController` and hands the authorization code to the new `POST /api/v1/auth/social/apple/native`. Which Apple client the code is exchanged for is read from the tenant's Apple connector by the app's client ID (`native_apps`), never from the request; the app's `user` object contributes the display name only and the address is whatever Apple puts in the ID token. The answer continues as the browser flow does (`{redirect}` to `/oauth/authorize` with the single-use ticket, or `{account_choice}` answered on `/api/v1/auth/social/provision`), so the session has a refresh token. In the Swift SDK: `signInWithApple(presentationAnchor:)`, `resolveAccountChoice(_:action:)` and `appleSignInMode` - the default falls back to the browser flow where the sheet cannot run or the service has no native endpoint.
- feat(auth,sdk/swift): the connectors listing tells an app whether it may sign in with Apple from the system sheet. `GET /api/v1/auth/social/connectors?client_id=gcid_xxx` adds `"native": true|false` to every connector for that client, `true` only for `apple` with that client in `native_apps`. A client that is not registered is answered `false` and still gets the connector, which stays valid for the browser flow; without `client_id` the field is absent and the listing is what it was. Nothing is said about any other client. The Swift SDK has `socialConnectors(clientID:)` and `GGIDSocialConnector.native` (nil on a service without the field, which reads as false), so an app can decide its button from the listing instead of a build-time switch. Regression: `TestSocialConnectors_*`, `TestSocialConnectorRows_OnADatabase` (the query on a real database), `SocialConnectorTests` in the SDK.
- feat(auth,sdk/swift): an account that a social sign-in made can be deleted without a password (App Store guideline 5.1.1(v)). `POST /api/v1/auth/account/delete` accepts `apple_code` and `client_id` beside the access token: the code of one fresh authorization is exchanged and the account is deleted only when the Apple Account is the account's own. A password offered for an account that has none answers `password_not_set` - it answered `password_verification_failed`, which sent the person back to type another password. The endpoint writes a stable `error_code` beside its envelope, and the Swift SDK has `deleteAccount(presentationAnchor:)` beside `deleteAccount(password:)`.
- feat(sdk/swift): an app declares the sign-in methods it offers (`GGIDConfig.signInMethods`, for example `[.apple]`) and `signInOptions()` returns those of them the tenant enables, so a sign-in screen renders nothing the app did not declare - password forms included.
- fix(sdk/swift): `socialConnectors()` reads the list the service sends. The parser expected a bare array, as did the only test that covered it; the service answers `{"connectors": [...]}`, so the call threw `invalidResponse` against every deployment and no connector button could appear. Both shapes are read now, and neither is not an empty list.
- fix(oauth): a refresh request without a `scope` parameter is for the scope that was granted (RFC 6749 §6). It was read as "no scope": the refreshed access token carried none, `openid` had left the grant so no ID token was issued (OIDC Core §12), and the rotated refresh token stored the empty list. The ID token from the sign-in was all the session had, and it lives an hour - a relying party that goes by it refused the session from then on, while the access token went on refreshing. Every SDK sent its refreshes without the parameter. A session that was already refreshed under the old reading has an empty grant and signs in again once; one started after this change keeps a fresh ID token for as long as it refreshes.
- fix(sdk/swift): `validSession()` and `refresh()` look at the ID token's own `exp` as well as at the access token's, and the refresh request names the scopes the session was granted. That alone gets a fresh ID token from a server that still has the old reading, so this build ends the refusals above before the server change is deployed.
- fix(auth): a social sign-in is matched to an existing account by address only when that account has verified the address. The match went by the provider's word alone: an account registered with somebody else's address - unverified, as any registration is before its link is opened - received that person's first Apple or Google sign-in, who was then signed into an account whose password the registrant knows (pre-account hijacking). Such a sign-in now gets the account-choice page, whether or not the tenant asks for it.
- fix(auth): a first social sign-in can create an account. It was requested under the identity's own address, which the identity service refuses as a username (#255 R103), so every provider that answers with an address failed with `500 failed to provision user`, on the account-choice page and without it. The account takes the local part of the address, or the provider with the identity's id; a name another account holds gets a tag of the identity's id. An address an account already holds is answered with `email_taken`, with wording for it on the page in English and Chinese.
- fix(auth): an account created by a social sign-in records its address as verified when the provider vouches for it, as the mailed link does for a password account. It is what lets a later sign-in through another provider be matched to the account by address.
- feat(auth,oauth): the password grant refuses an account whose email is not verified when `require_email_verification` is on (off by default; the chart sets it on both services with one value). The token endpoint answers `invalid_grant` with `email_verification_required` after the password check, so a wrong password still learns nothing about the account. The hosted login page says so under the password box and resends the link; the resend is anonymous through the gateway, takes a username as well as an address, answers "sent" the same way for an account that does not exist, and is rate limited per account it decides for.
- feat(gateway): user registration (`POST /api/v1/auth/register`) has a budget of its own at the gateway: 60 requests per hour per caller address (a burst of 60, then one a minute). It sat only in the general anonymous bucket, under which one address could create accounts by the hundred per minute. `GATEWAY_REGISTER_RATE_PER_HOUR` sets the budget and `0` removes it. The budget is per address only where the gateway is told the caller's address; where it is not, all anonymous callers share one bucket, as `docs/guides/device-authorization-flow.md` says of the per-address budgets.
- feat(oauth): a public client may register a private-use redirect URI (RFC 8252 §7.1) in reverse-DNS form (`dev.ggid.web:/oauth/callback`), which is how a native app without an https origin receives the code. Bare schemes (`myapp:`) stay refused.
- feat(social): the Sign in with Apple connector signs a fresh client secret from the team's .p8 key for every exchange, checks Apple's ID tokens against its JWKS, and reads the name and email of a first authorisation from the `form_post` callback.
- fix(deploy): migration 084 creates `oauth_clients.auth_methods`. The OAuth service has read and written the column since it started rendering per-client login tabs, but no migration created it: on a database built from these files every client lookup failed, so no token could be issued.
- feat(deploy): outbound SMTP for verification mail (`SMTP_HOST`, `SMTP_PORT`, `SMTP_TLS_MODE`, `SMTP_USER`, `SMTP_FROM`; the password as a secret reference).
- fix(oauth): the access token of the device flow (RFC 8628) names its client as audience. It carried the literal audience "ggid", while the gateway accepts a token outside its configured audience only as a client-audience access token, and one that carries a `client_id` must list that client among its audiences. So the flow answered `200` and every authenticated route then answered `401`. Found by the r263 live check on 2026-12-10: `userinfo` with a fresh device-flow token answered `401`, the same user's authorization-code token `200`. Regression: `TestDeviceAccessTokenNamesItsClientAsAudience`
- fix(auth): account deletion (`POST /api/v1/auth/account/delete`) revokes the access tokens the user already holds, before it deletes anything. The handler ended the sessions and the refresh tokens, but a token issued earlier stayed valid until it expired: up to 15 minutes, an hour for a device-flow token (verified on the r262 deployment: `/api/v1/auth/me` answered `200` after the deletion). The deletion now records a per-user issued-at watermark, which the gateway checks on every request, so each token issued before the deletion is refused whatever session it belongs to. If that step fails the request answers `500` and nothing is deleted, so the user can retry. Regression: `TestAccountDeletionRevokesTokensBeforeItDeletesAnything`, `TestAccountDeletionReportsAFailedRevocation` (#850)
- fix(oauth,gateway): RFC 8628 device authorization works end to end (#850 R5). The request is anonymous at the gateway under its three names (`/api/v1/oauth/device_authorization`, `/device_authorize`, `/device`); only `/device` was public, so the name the discovery document advertises and the RFC name the CLI posts to both answered `401` and no device could start the flow. `verification_uri` is built from the configured issuer and carries the tenant - it was a domain the deployment no longer owns, and without the tenant the hosted page could not tell which tenant the user is signing in to - and `verification_uri_complete` adds the user code. A refused request answers `400 invalid_client` (unknown client), `400 unauthorized_client` (disabled client) or `429 too_many_requests` instead of `500 internal error`. The limit is 60 per hour per source address, 1000 per client and 2000 per tenant; it was 10 per hour per client, so every user of one client shared ten sign-ins an hour. User codes are matched whatever case they are typed in. The confirmation page offers Deny next to Allow and names the user by the login token, never by a value the page supplies. Behavior change for devices that stored `verification_uri`: use the value from each response as it is. The access token the flow then issued was still refused by the gateway until the entry above. Regression: `TestDeviceAuthorize_ThroughTheRouter`, `TestDeviceAuthorize_ErrorsCarryTheirCause`, `TestDeviceAuthorization_UsersOfOneClientDoNotShareABudget`, `TestRouter_DeviceAuthorizationRequestIsAnonymous`, `TestRouter_DeviceApprovalNeedsAToken`, `TestHostedDevicePageIdentifiesTheUserWithTheToken`
- fix(auth): account deletion (`POST /api/v1/auth/account/delete`) revokes the user's OAuth refresh tokens and purges the password history; both statements named columns that the deployed schema does not have (`oidc_refresh_tokens.revoked_at`, `password_history.tenant_id`) and failed on every deletion with SQLSTATE 42703, behind a logged error, while the request still answered `200`. The refresh grant already refused those tokens through the session and user checks, so the gap was one missing layer plus a password history that was never purged (#1028). r262 (#1030) fixes the purge call, which #1028 left with one argument too many (`mismatched param and argument count` on every deletion), and adds a test that runs the statements with the handler's argument counts
- fix(gateway): client-audience access tokens (`aud` = OAuth client_id) are accepted on every authenticated route instead of `GET /api/v1/oauth/userinfo` only, so SDK and third-party apps can call their own account routes (`/api/v1/auth/me`, account deletion, logout) with the token they received; management routes answer `403` without an admin scope. Outside the userinfo request the rule is limited to user access tokens: a `client_credentials` token (no user behind it, `sub` = the nil UUID) still has to carry the configured audience (#1022, #1025)
- fix(auth): social sign-in reads and allowlist-checks `redirect_uri` and wires the provider callback (the callback used to be served by the start endpoint, which answered `400 tenant context required`, so a sign-in could never complete) and adds an authorization-code + PKCE mode, so a social session carries a refresh token; the Swift SDK signs in through it (#1023)
- fix(gateway): #323 R136 - the in-memory `quickstartInitialized` flag no longer short-circuits the DB check in `GET /api/v1/system/initialized` and `POST /api/v1/system/bootstrap`. Before, a gateway restart in the tenant-created / admin-pending window (identity or auth unreachable mid-bootstrap) reported `initialized:true` and every bootstrap retry 409-ed with "System is already initialized" while no admin existed - an unrecoverable lockout with no console login and no bootstrap. `initialized` now means a tenant exists AND a granted admin row is in the DB; status probes the same criterion and the resume-state retry succeeds. Verified 2026-11-30 live on the k3s `ggid` release (image `gateway:r136-c33ebcf6`, previously `r59-359d7037f`): status `{"initialized":false,"tenant_count":1,"user_count":0}` -> `POST /api/v1/system/bootstrap` **201** where r59 returned 409. Regression: `TestBootstrap_InitializedFlagDoesNotShortCircuitDBCheck`, `TestSystemStatus_ProbeFailureKeepsCachedState`.
- fix(identity): `POST /api/v1/tenants` requires `platform:admin` scope, closing ungated enterprise-plan self-assignment (#959)
- fix(gateway): fresh-install bootstrap (`POST /api/v1/system/bootstrap`) carries `platform:admin` on its first-tenant hop to identity - the hop is signed by the loopback/token-gated, fail-closed bootstrap handler, which is the only caller that can mint the first tenant before any admin exists. Without it a fresh install 403s end to end with `platform admin scope required` (#959 R59). The register hop to auth is now relay-signed too (helm deployments with a shared `GGID_INTERNAL_SECRET` 403ed it as the last unsigned bootstrap call). Identity headers are set BEFORE relay signing - `X-Scopes` is part of the signed HMAC payload, so signing first yields `invalid relay signature`. Regression: `TestBootstrap_TenantCreateCarriesPlatformAdminScope`.
- feat(auth,oauth,identity): anonymous device users (R279). A device with no account gets a real identity: `POST /api/v1/auth/anonymous` mints tokens for an anonymous user bound to the `device_id` (the `is_anonymous` claim travels in every token; the same device signs back into the same identity; refresh keeps it anonymous; `POST /api/v1/auth/account/delete` with the bearer alone deletes it and releases the device slot). The server-to-server `auth_ticket` grant (`POST /oauth/token`, `grant_type=auth_ticket`) exchanges a password-verification ticket for tokens without a browser redirect, so a native app can provision. `POST /api/v1/auth/provision` gains `action: "adopt"`: an Apple sign-in claims the anonymous identity, and the `sub` does not change, so everything the device stored stays reachable. Migration 086 makes the e-mail nullable for anonymous users and replaces the unique (tenant, e-mail) constraint with a partial index. The gateway's token-exempt `publicPaths` lists the new endpoint; helm gives auth `OAUTH_SERVICE_URL` (it fell back to `http://oauth:9005`, which is not the service name in production) and the oauth-ingress network policy admits auth. Verified on production with a ten-step probe (anonymous login, identity reuse, refresh, deletion, re-login, adopt with a deleted token).
- fix(gateway): `client_secret_basic` passes through on the OAuth client-auth endpoints (R280). `JWTAuth` on a public path deleted every non-Bearer `Authorization` header as a forged token (R226) before proxying; on `/oauth/token`, `/oauth/revoke` and `/oauth/introspect` that header is the OAuth client's own credential (RFC 6749 §2.3.1, advertised in the discovery document). With it gone the oauth service saw neither credentials nor a form `client_id`, could not resolve the tenant, and every confidential client using Basic got `400 missing or invalid tenant context` - the first confidential client, the burrow admin console, hit it on its first code exchange. The header is now passed through for exactly those three endpoints (the oauth service validates it); every other public path keeps the strip, and a Bearer that fails validation is still stripped on those endpoints too. Regressions: `TestJWTAuth_ClientBasicAuthPassesThrough_OnOAuthClientAuthEndpoints`, `TestJWTAuth_ForgedBearerStillStripped_OnTokenEndpoint`.

## [v1.0-stable] - 2026-07-19

### Performance
- perf(auth): Argon2id env-tunable params + Redis session cache → login 258ms → 148ms (-43%)
- perf(gateway): Enhanced metrics middleware with per-route histograms
- perf(identity): PG indexes + Redis cache for user lookups

### OpenAPI / API
- feat(gateway): OpenAPI 3.1 spec — 723 paths, 47 requestBodies, 222 responseSchemas, 29 component schemas
- feat(gateway): EnhancedOperation builder for schema-rich endpoint definitions (top 80 endpoints)
- feat(gateway): Dynamic spec generation replaces static templates.go (fixes JSON parse errors)
- feat(gateway): Swagger UI at /docs with interactive API explorer
- feat(gateway): 4 Grafana dashboards (overview, auth-metrics, api-performance, security-overview)

### Security & Compliance
- feat(audit): Compliance framework mapping — SOC2 Type II (15 controls, 5 trust principles)
- feat(audit): ISO 27001 Annex A (10 key controls A.5~A.16)
- feat(audit): CCM cross-references (15 existing controls linked to framework mappings)
- feat(audit): GET /api/v1/audit/compliance-mapping?framework=soc2|iso27001
- feat(gateway): CORS strict defaults — no wildcard, dev-mode only
- feat(auth): Session invalidation triggers (password change, role revoke, admin lockout)
- feat(auth): Multi-hash password verifier (bcrypt/PBKDF2/scrypt/SSHA/Argon2id)
- feat(auth): Transparent password rehash on login (legacy → Argon2id)
- feat(auth): Conditional access policy integration
- feat(policy): SoD (Separation of Duties) → PG persistence
- feat(identity): NHI (Non-Human Identity) memory→PG dual-write migration
- feat(identity): Privilege creep detection with PG repo
- feat(identity): PAM session recording (API-level)
- feat(identity): Access review scheduling
- feat(oauth): JWT 90-day auto-rotation with grace period + audit callback

### DevOps & Infrastructure
- feat(deploy): Prebuilt binary Docker build pipeline (scripts/build-all-images.sh)
- feat(deploy): `make docker-push-services` — one-command 8-image build + push
- feat(deploy): Dockerfile.service — lightweight alpine + healthcheck for Go services
- feat(deploy): 38 SQL migrations (including compliance_mappings, RLS, dormant accounts)
- fix(gateway): defaultPrivateKeyPath off-by-one bug (len 11 → 10, "public.pem")

### Testing & Quality
- fix(test): Data race in key_rotation_test (sync.Mutex on auditCalls, channel-based wait)
- fix(test): Timing flakiness in StartAutoRotation tests (2s timeout for slow CI)
- test: go vet ./... zero warnings
- test: golangci-lint v1.64.8 CI green
- test: E2E 11/11 PASS
- test: UI smoke 822/828 (99.3%)

### Frontend
- feat(console): i18n lazy loading (3.3MB → per-language on-demand)
- feat(console): Dark mode support
- feat(console): Mobile responsive layout
- feat(console): Pagination on all list views
- feat(console): Version badge in navigation

### Documentation
- docs: Production deployment guide (AWS/GCP/Azure)
- docs: Build verification checklist
- docs: API conventions guide
- docs: Security hardening guide
- docs: Performance baseline document
- docs: Testing automation guide

## [Unreleased]

### ✨ Features

#### Authentication
- feat(auth): WebAuthn/FIDO2 enterprise features — Conditional UI, AAGUID allowlist, Device Public Key
- feat(auth): Temporary Access Pass (TAP) for passkey recovery
- feat(auth): JIT MFA enrollment for high-risk users
- feat(auth): Break-glass emergency access
- feat(auth): Impossible travel detection
- feat(auth): VPN/proxy detection
- feat(auth): Adaptive MFA with risk-based step-up
- feat(auth): Session management with risk-based timeout
- feat(auth): Device posture compliance checks
- feat(auth): Passwordless authentication (magic link, biometric)

#### Authorization
- feat(policy): Unified PDP (Policy Decision Point) — RBAC + ABAC + ReBAC + risk overlay
- feat(policy): ReBAC engine (Zanzibar-style) with Redis caching
- feat(policy): PAM JIT (zero standing privilege)
- feat(policy): Token Exchange (RFC 8693) with delegation chains
- feat(identity): PostgreSQL Row-Level Security (27 tables, tenant isolation)

#### OAuth / OIDC
- feat(oauth): OAuth 2.1 with PKCE, PAR, JAR, DPoP
- feat(oauth): Rich Authorization Requests (RAR)
- feat(oauth): Dynamic Client Registration (RFC 7591)
- feat(oauth): Client versioning + lifecycle management
- feat(oauth): Consent cascade (GDPR Art. 17, token/session revocation)
- feat(oauth): SCIM 2.0 outbound provisioning
- feat(oauth): AI Agent Identity (RFC 8693 agent token exchange)

#### Security
- feat(audit): ITDR with 15 MITRE ATT&CK detection rules
- feat(audit): UEBA behavioral baseline deviation (isolation forest)
- feat(audit): SOAR integration with automated response playbooks
- feat(audit): Hash-chained audit trail (HMAC-SHA256, tamper-evident)
- feat(audit): WORM storage (append-only PG + S3 Object Lock)
- feat(audit): Merkle tree accumulation (hourly roots)
- feat(audit): Continuous tamper detection + alerting
- feat(audit): Webhook engine (HMAC signed, retry, dead-letter)

#### Zero Trust
- feat(gateway): ZTNA Access Broker with posture-gated routing
- feat(gateway): CAE (Continuous Access Evaluation) middleware
- feat(gateway): DLP egress control (PII detection + redaction)
- feat(gateway): Hierarchical rate limiting (per-user/key/IP/endpoint)
- feat(gateway): Circuit breaker per-backend
- feat(gateway): WASM plugin architecture (wazero)
- feat(gateway): Security headers (CORS, HSTS, CSP, X-Frame-Options)
- feat(identity): MDM integration (Intune + Jamf connectors)
- feat(identity): Device certificate provisioning (SCEP + internal CA)
- feat(identity): Secret Broker (zero-trust secret injection)
- feat(identity): CMK/KMS (7 providers) with field-level encryption

#### Platform
- feat(identity): Tenant quota engine (5 dimensions, 3 tiers)
- feat(identity): HR-driven JML (Joiner-Mover-Leaver) automation
- feat(identity): Dormant account detection + ghost account reconciliation
- feat(identity): Decentralized Identity (W3C DID/VC) with OID4VCI/OID4VP
- feat(audit): Compliance automation (SOC2/ISO27001/NIST evidence collection)
- feat(org): Multi-tenant with RLS isolation
- feat(all): Graceful shutdown (SIGTERM handling)
- feat(all): Distributed tracing (W3C + OpenTelemetry)
- feat(all): Prometheus metrics (14 alert rules + Grafana dashboards)

### 🔒 Security

- security(audit): 8 new ITDR detection rules (consent phishing, MFA fatigue, token theft, session hijack, mass creation, federation anomaly, MFA bypass, mass export)
- security(gateway): CORS + security headers enforcement
- security(identity): PostgreSQL RLS on 27 tenant tables
- security(auth): Device fingerprint session binding
- security(crypto): Automated key rotation (dual-key pattern)

### 🐛 Bug Fixes
- fix(oauth): TestGapRegression_ClientVersioning_CRUD — oauthMapRepo in-memory fallback
- fix(gateway): SecurityHeadersConfigurable undefined symbols
- fix(gateway): GetCORSConfig → GetTenantCORS rename
- fix(md): Jamf test assertion logic
- fix(console): 49 useState crash bugs fixed (all pages now use proper useEffect)

### 📚 Documentation

- docs: 48 research documents covering Zero Trust, MDM, CMK/KMS, DLP, Service Mesh, ITDR, PETs, compliance, and more
- docs: 254 backlog items (KB-001 to KB-254)
- docs: Console feature pages F-42 through F-94
- docs: User guides for SCEP, HR lifecycle, webhook delivery, RLS, backup/DR

### 🔒 v1.0-beta Stability Phase

#### Quality & Testing
- test: 52 API security tests (auth/authz boundary cases across 25+ endpoints)
- test: 33 E2E integration tests (full gateway request lifecycle)
- test: Data race detection — 2 races found and fixed (atomic.Bool, atomic.Int32)
- test: go test -race ./services/gateway/... — clean
- test: 43/43 console page regression verification (all 200)
- docs: Quality baseline report (API latency, race detection, coverage)
- docs: Testing strategy (4-layer pyramid, CI pipeline, coverage targets)

#### Performance
- perf: API latency baseline — all 5 core endpoints < 200ms (25-167ms)
- perf: Login 167ms, Users 54ms, Policies 37ms, Audit 59ms, Sessions 25ms

#### Frontend
- feat: F-140 i18n audit — hardcoded strings → t() across console
- feat: F-141 a11y improvements — aria-label, label, alt text
- feat: Navigation system refactor (8 functional domains + search + collapse)
- feat: First-time setup wizard (5-step guided onboarding)
- feat: Console experience polish (404/error boundary/loading skeleton/page titles)
- fix: tsc TS7006 errors 834 → 4 (-99.5%)

#### Backend
- fix: KB-312 error handling unification (writeError → writeJSONError)
- fix: Unused imports cleanup
- fix: Data race in TimeoutMiddleware and JWKS refresh tests
- fix: NHI repo nil pool guard (EnsureSchema panic prevention)

#### Documentation
- docs: Documentation completeness audit — 95.7% feature coverage (45/47)
- docs: China GM (SM2/SM3/SM4) compliance guide
- docs: Temporary Access Pass (TAP) guide
- docs: Product overview, admin quickstart, integration guide
- docs: Getting started, testing strategy, quality baseline
- docs: GAP convergence report — 12 critical gaps resolved

#### Security
- docs: KB-313 Security checklist
- test: API security test coverage: no-token, invalid-token, cross-tenant, rate-limit, JSON injection, oversized body, header injection
- fix: 0 make(map) in non-cache production code

### 📊 v1.0-beta Final Statistics

- **Console pages**: 825
- **Test functions**: 4461 (including 85+ API security, 33 E2E)
- **API endpoints**: 864+
- **OpenAPI paths**: 704 (81% coverage)
- **SDKs**: 11 languages
- **Code migrations**: 32 SQL migration files
- **User guides**: 364
- **Research documents**: 292
- **CI pass rate**: >90%
- **tsc TS7006**: 4 (from 834, -99.5%)
- **Documentation coverage**: 95.7%

## [v0.1.0] - Initial Release

### Added
- Core microservices: gateway, auth, identity, oauth, policy, audit, org
- OAuth 2.1 with PKCE
- RBAC + ABAC authorization
- PostgreSQL + Redis + NATS infrastructure
- Docker Compose deployment
- K8s deployment manifests
- Go SDK (production-ready)
- React Console (504 files)

---

*This changelog will be auto-generated from conventional commits in future releases using git-cliff.*
