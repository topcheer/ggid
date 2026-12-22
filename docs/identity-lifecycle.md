# Identity Lifecycle Management

Complete guide to user identity lifecycle in GGID — from registration to deletion.

---

## Lifecycle States

```
                 ┌──────────┐
                 │  (none)  │
                 └────┬─────┘
                      │ Register
                      ▼
               ┌────────────┐
          ┌───►│   Active   │◄─── Activate
          │    └──────┬─────┘
          │           │
    Unlock│     ┌─────┴──────┬──────────┐
          │     │            │          │
          │     ▼            ▼          ▼
          │ ┌────────┐ ┌──────────┐ ┌────────┐
          └─┤ Locked │ │ Inactive │ │Deleted │
            └────────┘ └────┬─────┘ └────────┘
                            │ Reactivate
                            ▼
                      ┌──────────┐
                      │  Active   │
                      └──────────┘
```

| State | Can Login | Visible in Lists | Data Retained | API Access |
|-------|:---------:|:----------------:|:-------------:|:----------:|
| Active | Yes | Yes | Yes | Yes |
| Locked | No | Yes | Yes | No |
| Inactive | No | Yes | Yes | No |
| Deleted | No | No (soft) | Audit trail only | No |

---

## Registration

### Self-Registration

```bash
POST /api/v1/auth/register
{
  "username": "john.doe",
  "email": "john@example.com",
  "password": "SecurePass@123"
}
# → Creates user (status: active, email_verified: false)
```

### Admin-Created

```bash
POST /api/v1/users
{
  "username": "jane.doe",
  "email": "jane@example.com",
  "display_name": "Jane Doe"
}
# → Creates user (status: active, email_verified: false)
```

### SCIM Provisioned

```bash
POST /scim/v2/Users
{
  "userName": "scott@example.com",
  "emails": [{"value": "scott@example.com"}],
  "active": true
}
# → Creates user (status: active, email_verified: true)
```

### LDAP Auto-Provision

When `LDAP_AUTO_PROVISION=true`, first LDAP login creates the user:
1. User authenticates via LDAP bind
2. GGID searches LDAP entry for attributes
3. Creates GGID user from LDAP attributes
4. Issues JWT

---

## Anonymous Device Users

A native app on a fresh device can start a session before anyone has signed
in. `POST /api/v1/auth/anonymous` gives the device a user of the tenant that
belongs to that device, and a token set for it. Nothing is proven except the
device: no password, no e-mail, no social identity.

```bash
POST /api/v1/auth/anonymous
X-Tenant-ID: <tenant uuid>
{
  "device_id": "7F3A9C2E-1B4D-4E6A-9C8D-0A1B2C3D4E5F",
  "platform": "ios",              # ios | macos | android
  "client_id": "<public OAuth client of the tenant>"
}
# → 200
{
  "sub": "<user id>",
  "access_token": "...", "refresh_token": "...", "id_token": "...",
  "token_type": "Bearer", "expires_in": 900, "scope": "openid profile offline_access"
}
```

- `device_id`: 8-128 printable ASCII characters without spaces; the app
  generates it once and keeps it. The same `device_id` always gets the same
  `sub`.
- `client_id`: an enabled **public** client of the tenant (the device holds
  no secret). Unknown or non-public: `404`.
- Rate limit: 10 requests per minute per device and per source address
  (`429`, `Retry-After`).
- Audit: `anonymous.created` (the call that made the row) and
  `anonymous.token_issued` (every call that answered tokens).

### The row

The first call for a device creates a user row the way the social JIT makes
one, minus the person:

| column | value |
|---|---|
| `username` | `anon_` + 16 hex characters |
| `email` | `''` (the partial unique index on e-mail leaves `''` free) |
| `password_hash` | `''` (no password) |
| `status` | `active` |
| `email_verified` | `false` |
| `is_anonymous` | `true` |
| `anonymous_device_id` | the `device_id` |

`(tenant_id, anonymous_device_id)` is unique among anonymous users
(`users_tenant_anonymous_device_uk`). Two first calls for one device race on
that index; the loser re-reads the winner's row and answers with it, so a
device never gets two users.

### Tokens, refresh, claims

The tokens are the OAuth service's to issue. The auth service mints a
one-time `auth_ticket` for the user (`openid profile offline_access`, 60 s,
single use, bound to user and tenant) and redeems it at the token endpoint
with the `urn:ggid:grant-type:auth-ticket` grant, server to server:

```bash
POST /oauth/token
X-Tenant-ID: <tenant uuid>
Content-Type: application/x-www-form-urlencoded

grant_type=urn:ggid:grant-type:auth-ticket&ticket=<ticket>&client_id=<public client>
# → access_token, token_type, expires_in, refresh_token, id_token, scope
```

Only a public client of the ticket's tenant may redeem a ticket; a ticket
is consumed on the first attempt, whoever presents it. The auth service
reaches the OAuth service at `OAUTH_SERVICE_URL` (default `http://oauth:9005`,
the compose service network; point it at the OAuth service of your deployment).
The refresh token
works with the ordinary `refresh_token` grant (rotation, reuse detection, a
fresh ID token), and no e-mail-verification or password gate applies to
these users.

Every access token, ID token and `/oauth/userinfo` response carries
`is_anonymous`: `true` for an anonymous device user, `false` for everyone
else, and the refresh grant keeps it on rotation. Holders of the token can
tell a device session from a signed-in one without reading the ID token.

### What such a user may do

An anonymous user is a real user of the tenant with a session, so it can do
whatever an unprivileged, unverified account can do; policy and the client's
scopes decide the rest. Nothing about the row keeps it from being deleted or
locked like any other account.

**Part B (not yet implemented):** adopting an anonymous user into a
signed-in account (keeping what the device stored under its `sub`), and
self-service deletion of an anonymous user.

---

## Email Verification

After registration, users receive a verification email:

```bash
# Trigger verification email
POST /api/v1/auth/email/verify/request
{"email": "john@example.com"}

# User clicks link → verify
POST /api/v1/auth/email/verify
{"token": "token-from-email"}
# → Sets email_verified = true
```

### Unverified User Behavior

- Can log in (unless policy requires verified email)
- Cannot use password reset (email not verified)
- Audit event logs `email_verified: false`

### Forced Verification Policy

```bash
PUT /api/v1/settings/security
{"require_email_verification": true}
```

Blocks login for unverified users after grace period (default: 7 days).

---

## Activation / Deactivation

### Lock (Admin Action)

```bash
POST /api/v1/users/{user_id}/lock
{"reason": "Security incident"}
# → status: locked, JWT revoked, audit event published
```

Locked users:
- Cannot log in
- Existing tokens added to Redis blocklist
- Appear in user lists (for audit)

### Unlock

```bash
POST /api/v1/users/{user_id}/unlock
# → status: active
```

### Deactivate (Soft Disable)

```bash
PATCH /api/v1/users/{user_id}
{"status": "inactive"}
# → status: inactive (retained for reactivation)
```

Inactive users:
- Cannot log in
- Not counted as active users
- Can be reactivated

### Reactivate

```bash
PATCH /api/v1/users/{user_id}
{"status": "active"}
```

---

## Deletion

### Soft Delete (Default)

```bash
DELETE /api/v1/users/{user_id}
```

Cascade deletes:
- `users` row removed
- `credentials` deleted
- `user_roles` deleted
- `org_members` deleted

Audit events retain `actor_id` as NULL (compliance trail preserved).

### Hard Delete (GDPR Erasure)

For complete data removal (GDPR Article 17):

```bash
DELETE /api/v1/users/{user_id}?hard=true
```

Removes all references including:
- User row
- All associated data
- Audit events anonymized (actor_id → NULL, actor_name → "deleted user")

### By the User (Self-Service)

```bash
POST /api/v1/auth/account/delete          # with the session's access token
{"confirm": "DELETE", "password": "..."}  # or {"confirm": "DELETE", "apple_code": "...", "client_id": "..."}
{"confirm": "DELETE", "password": "...", "apple_code": "...", "client_id": "..."}  # a password and a linked Apple identity
```

The account is soft-deleted and what let it sign in goes with it: sessions,
tokens, credentials, MFA devices, passkeys and social sign-in identities. It
also gives up its email address and username, which are replaced by a
placeholder that names the account's id, so the same person can sign up again
with the same address - as a new account. An admin restore brings such an
account back without its former address and username, and without the
passkeys it had: new ones have to be registered.

A passkey signs an account in only while that account is active, as a
password does. One left behind by an account deleted earlier does not sign
the deleted account in again.

The person's Sign in with Apple authorization is taken back as well when the
request carries what does it - Apple asks this of an app that lets accounts
be deleted. What does it is a refresh token of an exchange made for the
request, which is why the service stores none:

- a deletion proven with `apple_code` (an account without a password) takes
  the authorization back for the app the person is deleting through;
- a deletion proven with a password takes nothing back at Apple unless the
  client sends an `apple_code` beside the password. A client should, for an
  account with a linked Apple identity.

Without it the authorization stands until the person stops it themselves, in
the list of apps using Sign in with Apple in their Apple Account settings.
The audit event `user.social_grant.revoke` records what became of it:
`success`, or `failure` with the reason in the event - `no_code` (an account
with an Apple identity, deleted on a password alone), `no_token`, `refused`
(Apple refused) or `unreachable` (Apple did not answer). The account is
deleted all the same in every case: erasure is not held back by it.

---

## Account Recovery

### Password Reset Flow

```
User requests reset
      │
      ▼
GGID generates token (Redis, TTL=30min)
      │
      ▼
Email sent with reset link
      │
      ▼
User clicks link → enters new password
      │
      ▼
Token verified, password updated
      │
      ▼
All sessions revoked (security)
      │
      ▼
Audit event: password.reset
```

```bash
# Step 1: Request
POST /api/v1/auth/password/forgot
{"email": "john@example.com"}

# Step 2: Reset
POST /api/v1/auth/password/reset
{"token": "reset-token", "new_password": "NewPass@456"}
```

### MFA Reset (Admin)

When user loses MFA device:

```bash
DELETE /api/v1/users/{user_id}/mfa
# Clears all MFA credentials
# User must set up MFA on next login (if required)
```

Audit event: `mfa.disable` (actor: admin, reason: "account recovery")

### Magic Link Recovery

```bash
POST /api/v1/auth/magic-link
{"email": "john@example.com"}
# Bypasses password — user authenticates via email link
# Then can set new password via settings
```

---

## Session Management

### Active Sessions

```bash
GET /api/v1/auth/sessions
# Lists all active sessions for current user
```

### Revoke Session

```bash
DELETE /api/v1/auth/sessions/{session_id}
```

### Logout All

```bash
POST /api/v1/auth/logout-all
# Revokes all sessions, adds all JWTs to blocklist
```

---

## LDAP Sync

When LDAP is configured, user attributes sync on each login:

1. User authenticates via LDAP
2. GGID queries LDAP for latest attributes
3. Updates GGID user record (department, title, name)
4. If LDAP user is disabled → GGID locks the user

```bash
# Enable LDAP sync
LDAP_AUTO_PROVISION=true
LDAP_USER_FILTER=(sAMAccountName=%s)
```

### Scheduled LDAP Sync (Planned)

Future enhancement: periodic background sync (every 4 hours) to detect
LDAP changes without requiring user login.

---

## Lifecycle Audit Events

| Event | Trigger | Actor |
|-------|---------|-------|
| `user.register` | New registration | Self or system |
| `user.email_verified` | Email confirmed | Self |
| `user.update` | Profile updated | Self or admin |
| `user.lock` | Account locked | Admin |
| `user.unlock` | Account unlocked | Admin |
| `user.delete` | Account deleted | Admin |
| `password.reset` | Password reset via token | Self |
| `password.change` | Password changed | Self |
| `mfa.enable` | MFA method added | Self |
| `mfa.disable` | MFA method removed | Self or admin |
| `session.revoke` | Session revoked | Self or admin |
| `user.social_grant.revoke` | Sign in with Apple authorization taken back, not taken back, or left standing at account deletion | Self |
| `user.scim.create` | Created via SCIM | System (IdP) |
| `user.scim.update` | Updated via SCIM | System (IdP) |
| `user.ldap.sync` | Attributes synced from LDAP | System |
