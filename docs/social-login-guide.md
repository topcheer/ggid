# Social Login Configuration Guide

Complete guide for configuring social login providers in GGID: Google,
GitHub, Microsoft, Apple, GitLab, Discord, Slack, LinkedIn, and generic OIDC.

> **See also**: [OAuth Flows Guide](oauth-flows-guide.md) for the underlying
> OAuth 2.1 flows, [Configuration Reference](configuration-reference.md)
> for environment variables.

---

## Table of Contents

- [Supported Providers](#supported-providers)
- [Configuration Overview](#configuration-overview)
  - [Connectors per App](#connectors-per-app)
- [Provider Setup](#provider-setup)
- [Account Linking](#account-linking)
- [Attribute Mapping](#attribute-mapping)
- [Troubleshooting](#troubleshooting)

---

## Supported Providers

| Provider | Protocol | Key Fields | Docs |
|----------|----------|------------|------|
| Google | OAuth 2.0 / OIDC | email, name, picture | [Setup](https://developers.google.com/identity) |
| GitHub | OAuth 2.0 | login, email, name | [Setup](https://docs.github.com/apps) |
| Microsoft | OAuth 2.0 / OIDC | email, displayName | [Setup](https://learn.microsoft.com/entra) |
| Apple | OAuth 2.0 / OIDC | email (first time only), name | [Setup](https://developer.apple.com) |
| GitLab | OAuth 2.0 | email, username, name | [Setup](https://docs.gitlab.com/ee/integration/oauth_provider.html) |
| Discord | OAuth 2.0 | email, username, avatar | [Setup](https://discord.com/developers) |
| Slack | OAuth 2.0 | email, name, team | [Setup](https://api.slack.com/authentication) |
| LinkedIn | OAuth 2.0 | email, name | [Setup](https://learn.linkedin.com/developers) |
| Generic OIDC | OIDC | configurable | Any OIDC-compliant provider |

---

## Configuration Overview

### Environment Variables

```bash
# Enable social login
SOCIAL_LOGIN_ENABLED=true

# Redirect URL pattern: https://iam.example.com/oauth/callback/{provider}
SOCIAL_REDIRECT_BASE=https://iam.example.com/oauth/callback

# Per-provider config (see below)
GOOGLE_CLIENT_ID=...
GOOGLE_CLIENT_SECRET=...
GITHUB_CLIENT_ID=...
GITHUB_CLIENT_SECRET=...
```

### API Configuration

```bash
curl -X POST https://iam.example.com/api/v1/admin/social/providers \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "X-Tenant-ID: $TENANT" \
  -d '{
    "provider": "google",
    "client_id": "your-client-id.apps.googleusercontent.com",
    "client_secret": "your-client-secret",
    "scopes": ["openid", "email", "profile"],
    "enabled": true
  }'
```

### Connectors per App

The connectors above are the tenant's: every app of the tenant signs in with
them. An app can also own connectors. The sign-ins of an app use its own entry
for a provider when it has one, and the tenant's for every other provider, so
an app that owns nothing behaves exactly as before, and nothing set for one
app changes another.

In the console: **OAuth Clients → the app → Social connectors**. Pick a
provider, give its Client ID and secret, and save. *Switch off for this app*
keeps the entry but takes the provider off the app's list; *Remove* deletes the
entry, and the app goes back to the tenant's connector.

Through the API (`$CLIENT` is the app's public client id, `gcid_...`; the body
and the answers are those of the tenant's IdP config API, with `client_id`
added):

```bash
# List the connectors the app owns (only its own: empty until it has some)
curl https://iam.example.com/api/v1/tenants/$TENANT/clients/$CLIENT/idp-config \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "X-Tenant-ID: $TENANT"

# Give the app its own Google connector
curl -X POST https://iam.example.com/api/v1/tenants/$TENANT/clients/$CLIENT/idp-config \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "X-Tenant-ID: $TENANT" \
  -H "Content-Type: application/json" \
  -d '{"idp_type": "oidc", "name": "google", "config_json": {"client_id": "...", "client_secret": "..."}}'

# Switch it off for this app (the provider is then not offered to the app)
curl -X PUT https://iam.example.com/api/v1/tenants/$TENANT/clients/$CLIENT/idp-config/$CONFIG_ID \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "X-Tenant-ID: $TENANT" \
  -H "Content-Type: application/json" -d '{"enabled": false}'

# Remove it: the app goes back to the tenant's connector
curl -X DELETE https://iam.example.com/api/v1/tenants/$TENANT/clients/$CLIENT/idp-config/$CONFIG_ID \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "X-Tenant-ID: $TENANT"
```

- One entry per provider per app; a second is 409. An app the tenant does not
  have is 404.
- The tenant's connector for the same provider is not touched. Deleting the app
  deletes its entries.
- Apple's native sign-in (`native_apps`, below) is given to an app's own entry
  the same way as to the tenant's; the console form covers the Client ID and
  secret.
- A sign-in that names the app (the OAuth `client_id` parameter) resolves the
  connector by this rule when it starts and keeps it through the callback. A
  sign-in that names no app always uses the tenant's.
- Design and guarantees: [design/social-connectors-per-app.md](design/social-connectors-per-app.md).

### List Configured Providers

```bash
curl https://iam.example.com/api/v1/admin/social/providers \
  -H "Authorization: Bearer $TOKEN" \
  -H "X-Tenant-ID: $TENANT"
```

What an app would actually use, provider by provider:

```bash
curl "https://iam.example.com/api/v1/auth/social/connectors?tenant_id=$TENANT&client_id=gcid_xxx"
```

every connector carries `"scope"`: `client` for one the app owns, `tenant` for
the tenant's, `static` for one registered in the environment. A provider the
app switched off is absent from the app's list. Without `client_id` the answer
is the tenant's, as before.

---

## Provider Setup

### Google

1. Go to [Google Cloud Console](https://console.cloud.google.com/apis/credentials)
2. Create OAuth 2.0 Client ID (Web application)
3. Add authorized redirect URI: `https://iam.example.com/oauth/callback/google`

```yaml
social:
  google:
    client_id: "xxx.apps.googleusercontent.com"
    client_secret: "${GOOGLE_CLIENT_SECRET}"
    scopes: ["openid", "email", "profile"]
    redirect_url: "https://iam.example.com/oauth/callback/google"
```

**Returned attributes**: `email`, `email_verified`, `given_name`, `family_name`, `picture`, `locale`

### GitHub

1. Go to [GitHub Developer Settings](https://github.com/settings/developers)
2. Create OAuth App
3. Authorization callback URL: `https://iam.example.com/oauth/callback/github`

```yaml
social:
  github:
    client_id: "${GITHUB_CLIENT_ID}"
    client_secret: "${GITHUB_CLIENT_SECRET}"
    scopes: ["user:email"]
    redirect_url: "https://iam.example.com/oauth/callback/github"
```

**Returned attributes**: `login` (username), `email`, `name`, `avatar_url`, `company`, `location`

> GitHub email may be `null` if the user has set email privacy. The `user:email` scope allows fetching the primary email.

### Microsoft (Azure AD / Entra ID)

1. Go to [Azure Portal](https://portal.azure.com) → App Registrations
2. Register application, add redirect URI
3. Grant Microsoft Graph permissions: `openid`, `email`, `profile`

```yaml
social:
  microsoft:
    client_id: "${MS_CLIENT_ID}"
    client_secret: "${MS_CLIENT_SECRET}"
    tenant_id: "common"    # or specific tenant UUID
    scopes: ["openid", "email", "profile", "User.Read"]
    redirect_url: "https://iam.example.com/oauth/callback/microsoft"
```

**Returned attributes**: `email`, `displayName`, `givenName`, `surname`, `jobTitle`, `department`

### Apple

1. Go to [Apple Developer](https://developer.apple.com) → Certificates, Identifiers & Profiles
2. Create Services ID (not App ID) for Sign in with Apple
3. Configure Return URL: `https://iam.example.com/oauth/callback/apple`

```yaml
social:
  apple:
    client_id: "com.example.signin"        # Services ID
    team_id: "TEAMXXXXXX"
    key_id: "KEYXXXXXXX"
    private_key: "${APPLE_PRIVATE_KEY}"     # .p8 file contents
    scopes: ["email", "name"]
    redirect_url: "https://iam.example.com/oauth/callback/apple"
    native_apps:                            # apps that sign in from the system sheet
      "gcid_xxx": "com.example.app"         # OAuth client id -> App ID (Bundle ID)
```

**Apple-specific notes**:
- Apple provides `email` and `name` **only on the first login**. Store them immediately.
- Apple may provide a relay email (`xxx@privaterelay.appleid.com`).
- Private key is used for JWT client authentication (not client_secret).
- **Apps**: an iOS or macOS app can sign in from the system's own "Sign in with
  Apple" sheet instead of the browser. Register it with `native_apps`, which maps
  the app's OAuth client id to its App ID (Bundle ID). A client that is not
  registered is refused with `native_not_enabled` (HTTP 403). The app side is
  `signInWithApple` in the Swift SDK (see `sdk/swift/README.md`).
- **Asking whether an app may use it**: `GET /api/v1/auth/social/connectors?client_id=gcid_xxx`
  adds `"native": true` or `"native": false` to every connector for that client,
  `true` only for `apple` with `gcid_xxx` in `native_apps`. A client that is not
  registered is answered `false` and still gets the connector, which stays valid
  for the browser flow. Without `client_id` the field is absent, and nothing is
  said about any other client. The app side is `socialConnectors(clientID:)` in
  the Swift SDK; an app shows the button only when its `apple` connector reads `true`.
- The system sheet needs `team_id`, `key_id` and `private_key`: the client secret
  for an App ID is signed on demand. A pre-signed `client_secret` is bound to the
  Services ID and cannot be used for it.

The Social Login settings page has no field for `native_apps`; set it through the
IdP config API. `config_json` is replaced, so send every key. A sealed field sent
as `__GGID_KEEP__` keeps its stored value. `$APPLE_CONFIG_ID` is the `id` of the
tenant's `apple` entry of `GET /api/v1/tenants/$TENANT/idp-config`.

```bash
curl -X PUT https://iam.example.com/api/v1/tenants/$TENANT/idp-config/$APPLE_CONFIG_ID \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "config_json": {
      "client_id": "com.example.signin",
      "team_id": "TEAMXXXXXX",
      "key_id": "KEYXXXXXXX",
      "private_key": "__GGID_KEEP__",
      "native_apps": {"gcid_xxx": "com.example.app"}
    }
  }'
```

### GitLab

```yaml
social:
  gitlab:
    client_id: "${GITLAB_CLIENT_ID}"
    client_secret: "${GITLAB_CLIENT_SECRET}"
    scopes: ["read_user"]
    redirect_url: "https://iam.example.com/oauth/callback/gitlab"
    base_url: "https://gitlab.com"    # or self-hosted URL
```

### Discord

```yaml
social:
  discord:
    client_id: "${DISCORD_CLIENT_ID}"
    client_secret: "${DISCORD_CLIENT_SECRET}"
    scopes: ["identify", "email"]
    redirect_url: "https://iam.example.com/oauth/callback/discord"
```

### Slack

```yaml
social:
  slack:
    client_id: "${SLACK_CLIENT_ID}"
    client_secret: "${SLACK_CLIENT_SECRET}"
    scopes: ["openid", "email", "profile"]
    redirect_url: "https://iam.example.com/oauth/callback/slack"
```

### LinkedIn

```yaml
social:
  linkedin:
    client_id: "${LINKEDIN_CLIENT_ID}"
    client_secret: "${LINKEDIN_CLIENT_SECRET}"
    scopes: ["openid", "profile", "email"]
    redirect_url: "https://iam.example.com/oauth/callback/linkedin"
```

### Generic OIDC

For any OIDC-compliant provider (Okta, Auth0, Keycloak, etc.):

```yaml
social:
  oidc:
    client_id: "${OIDC_CLIENT_ID}"
    client_secret: "${OIDC_CLIENT_SECRET}"
    issuer: "https://your-provider.com"
    scopes: ["openid", "email", "profile"]
    redirect_url: "https://iam.example.com/oauth/callback/oidc"
    attribute_mapping:
      email: "email"
      name: "name"
      username: "preferred_username"
```

---

## Account Linking

### How Linking Works

When a user logs in via a social provider:

1. GGID checks if a user with that `email` exists
2. If yes → link the social account to the existing user
3. If no → auto-provision a new user (configurable)

### Account Choice (first sign-in)

A tenant can turn the silent auto-provisioning off for a provider with
`account_linking_prompt: true` in the provider's config. From then on a
provider identity that belongs to no account stops at an account-choice page:
nothing is written before the person decides. The page (or the app, which may
render its own) posts the choice:

```bash
POST /api/v1/auth/social/provision
Content-Type: application/json

{"state": "<state the account-choice page published>", "action": "create"}

# bind: prove control of an existing account with its password (mfa_code when it has MFA)
{"state": "...", "action": "bind", "username": "ada", "password": "...", "mfa_code": "..."}

# adopt: the device's anonymous session becomes the account (R279)
Authorization: Bearer <anonymous session's access_token>
{"state": "...", "action": "adopt"}

# → 200 {"redirect": "<the /oauth/authorize continuation>"}
```

| action | what happens | bearer |
|---|---|---|
| `create` | a new account is made for the identity, under a name derived from the address | none |
| `bind` | the identity is linked to the account whose password was proven | none |
| `adopt` | the anonymous device user the bearer names is converted in place - same `sub`, `is_anonymous` cleared, address and name from the provider, the identity attached; its refresh tokens stay valid | the anonymous session's access token |

`adopt` is for a native app that started an anonymous session
(`POST /api/v1/auth/anonymous`) before anyone signed in: what the device stored
under that `sub` stays with the person. The user the bearer names must be a
live anonymous user of the tenant of the pending sign-in; otherwise the
request is refused with `401` and the anonymous user is not touched.

The answers, with a stable `error_code` the page maps to its own wording:

| status | `error_code` | meaning |
|---|---|---|
| `400` | `invalid_state` | the `state` is unknown or expired (10 minutes): start the sign-in over |
| `400` | `invalid_request` | unknown action |
| `400` | `password_not_set` | `bind`: the account has no password - sign in to it links |
| `401` | `invalid_credentials` | `bind`: wrong password. `adopt`: no bearer, a bearer that does not verify, or one that names no live anonymous user of the tenant. The state is kept: refresh the session and post again |
| `409` | `email_taken` | the provider's address belongs to another account: sign in to that account. For `adopt` the anonymous user is left untouched |
| `409` | `already_linked` | the identity belongs to another live account. For `adopt` the anonymous user is left untouched |
| `503` | `server_error` | `adopt` without a database: nothing written, the state is kept |

Audit: `user.social_login` on every completed choice, `user.social_link` on a
`bind`, `anonymous.adopted` on an `adopt`. The lifecycle of an anonymous user is
in [identity-lifecycle.md](identity-lifecycle.md#anonymous-device-users).

### Configuration

```yaml
social:
  account_linking:
    enabled: true
    auto_provision: true            # Create user if not exists
    link_by_email: true             # Match existing users by email
    require_verified_email: true    # Only link if email is verified
    conflict_resolution: "link"     # link, deny, or merge
```

### Manual Linking

```bash
# Link a social account to an existing user
curl -X POST .../users/{user_id}/social-accounts \
  -d '{ "provider": "google", "provider_user_id": "google-12345", "email": "user@gmail.com" }'
```

### List Linked Accounts

```bash
curl .../users/{user_id}/social-accounts \
  -H "Authorization: Bearer $TOKEN"
```

```json
{
  "accounts": [
    { "provider": "google", "provider_user_id": "google-12345", "email": "user@gmail.com", "linked_at": "2024-01-15T10:00:00Z" },
    { "provider": "github", "provider_user_id": "gh-67890", "email": "user@example.com", "linked_at": "2024-01-10T15:00:00Z" }
  ]
}
```

### Unlink Account

```bash
curl -X DELETE .../users/{user_id}/social-accounts/{provider}
```

---

## Attribute Mapping

Map provider-specific attributes to GGID user fields:

```yaml
social:
  attribute_mapping:
    google:
      email: "email"
      first_name: "given_name"
      last_name: "family_name"
      display_name: "name"
      avatar_url: "picture"
    github:
      email: "email"
      username: "login"
      display_name: "name"
      avatar_url: "avatar_url"
    microsoft:
      email: "email"
      first_name: "givenName"
      last_name: "surname"
      display_name: "displayName"
```

---

## Troubleshooting

### Common Issues

| Issue | Cause | Fix |
|-------|-------|-----|
| `redirect_uri_mismatch` | Redirect URI not registered in provider | Add exact URI to provider config |
| `invalid_client` | Wrong client_id or secret | Verify credentials |
| `email_not_verified` | Provider email not verified | Require verified_email: false, or verify email |
| `state_mismatch` | State parameter mismatch (CSRF) | Check session/cookie configuration |
| `no_email_returned` | Provider didn't return email | Check scopes (need `email` scope) |
| `account_exists` | Email matches but linking disabled | Enable account_linking or use different email |

### Debug Mode

```bash
# Enable social login debug logging
curl -X PATCH .../admin/tenant/settings/social \
  -d '{ "debug": true }'

# Check logs
docker logs ggid-auth 2>&1 | grep -i "social\|oauth\|callback"
```

### Testing Callbacks

Use the built-in test endpoint:

```bash
# Simulate Google callback
curl .../oauth/callback/google?code=test_code&state=test_state
```

### Provider Connection Test

```bash
# Test provider connectivity
curl .../admin/social/providers/google/test \
  -H "Authorization: Bearer $ADMIN_TOKEN"
```

```json
{
  "provider": "google",
  "status": "connected",
  "discovery_url": "https://accounts.google.com/.well-known/openid-configuration",
  "response_time_ms": 120
}
```
