# GGIDClient - Swift SDK

Native client authentication for GGID on iOS 17+ / macOS 15+. SwiftPM,
Swift 6 language mode (strict concurrency), no third-party dependencies.

The SDK signs **end users** in without a browser (hosted-login verification or
the password grant), handles MFA and consent, refreshes and revokes tokens, and
keeps the session in the Keychain. It is the Swift counterpart of the
resource-owner flows in the other GGID SDKs (see `../INTERFACE_SPEC.md`).

> **Not in this SDK**: resource-server concerns (JWT/JWKS verification,
> permission checks, HTTP middleware). Only client authentication is covered.

## Requirements

| | |
|---|---|
| Swift toolchain | 6.0+ |
| Platforms | iOS 17+, macOS 15+ |
| Language mode | Swift 6 (`strict concurrency = complete`) |
| Dependencies | none (Foundation, Security, CryptoKit) |

## Installation

The package lives in `sdk/swift` of this repository (the `Package.swift` is
there, not at the repository root), so SwiftPM's URL form cannot address it
directly. Use one of:

- **Xcode, local package**: `File > Add Package Dependencies... > Add Local...`
  and select the `sdk/swift` folder of a checkout, then add `GGIDClient` to
  the app target. (Commit the checkout as a submodule or vendored copy so
  other machines and CI resolve the same path.)
- **Another `Package.swift`**:

  ```swift
  dependencies: [
      .package(path: "../ggid/sdk/swift")
  ]
  // target dependencies: .product(name: "GGIDClient", package: "swift")
  ```

- **Vendored copy**: copy the `sdk/swift` folder into your project and add it
  as a local package - it has no third-party dependencies.

A standalone repository (or a root-level `Package.swift`) is needed before
`.package(url: "https://github.com/topcheer/ggid.git", ...)` works.

## Quick start

```swift
import GGIDClient

// The hosted login page's form, without a web view: verify credentials,
// authorize with a one-time ticket, exchange the code with PKCE.
let config = GGIDConfig.production(
    clientID: "gcid_...", tenantID: "...",
    flow: .authorizationCode(redirectURI: "https://app.example.com/oauth/callback"))

// Or, when the client is allowed the password grant (one round trip,
// backup codes work, no ID token):
//   flow: .passwordGrant

let client = try GGIDClient(config: config)   // sessions live in the Keychain

switch try await client.signIn(username: "alice", password: "...") {
case .signedIn(let session):
    print(session.accessToken)
case .mfaRequired(let challenge):            // ask the user for a code
    let result = try await client.verifyMFA(challenge, code: "123456")
case .consentRequired(let consent):          // only first-party-less clients
    let session = try await client.approveConsent(consent)
case .passwordChangeRequired(let userID):
    break // send the user to the password-change screen
}

// Any later call: refreshes the session when it is about to expire.
let session = try await client.validSession()

// Profile: GET /api/v1/oauth/userinfo with the stored access token.
let profile = try await client.userProfile()

// Sign out: revokes both tokens and clears the Keychain item.
let report = await client.signOut()
```

## API

### Configuration

```swift
GGIDConfig.production(clientID:tenantID:flow:scopes:)   // issuer https://auth.ggid.dev
GGIDConfig(issuer:clientID:tenantID:scopes:flow:)       // any deployment
```

`scopes` defaults to `openid profile email offline_access`. `GGIDClient.init`
throws `GGIDError.invalidConfiguration` when the issuer, client or tenant is
missing, or the redirect URI of the code flow is malformed.

### Sign-in flows (`SignInFlow`)

| Flow | What happens | Tokens | Use when |
|---|---|---|---|
| `.authorizationCode(redirectURI:)` | `POST /api/v1/auth/verify` -> `auth_ticket`, `GET /oauth/authorize` (ticket + PKCE S256, the 302 is read, not followed), `POST /oauth/token` | access, refresh, **ID token** | the client has `authorization_code` + `refresh_token` grants (default for native apps) |
| `.passwordGrant` | `POST /oauth/token` with `grant_type=password` | access, refresh | the client is **also** allowed the `password` grant and you want a single round trip or backup codes |

The redirect URI is never opened - only the code is read from the `Location`
header - so a registered `https://` URI works without a custom URL scheme.

### Methods

| Method | Endpoint | Notes |
|---|---|---|
| `signIn(username:password:) -> SignInResult` | see above | `.signedIn`, `.mfaRequired`, `.consentRequired`, `.passwordChangeRequired` |
| `verifyMFA(_:code:) -> SignInResult` | the sign-in endpoint again, with `mfa_code` | TOTP / email / backup codes |
| `approveConsent(_:) -> Session` | `GET consent.consentURL` (the server records the approval and redirects with the code), then the token exchange | |
| `signUp(username:email:password:) -> String` | `POST /api/v1/auth/register` | returns the user id; self-service only |
| `validSession() -> Session` | refresh when < 60 s left | single-flight across concurrent callers |
| `refresh() -> Session` | `POST /oauth/token` `grant_type=refresh_token` | always rotates; old token becomes invalid |
| `userProfile() -> UserProfile` | `GET /api/v1/oauth/userinfo` | |
| `signOut() -> SignOutReport` | `POST /oauth/revoke` (access, then refresh) | never throws; the report says what the server revoked |
| `currentSession() -> Session?` / `clearSession()` | local | |
| `revoke(_:type:) -> Bool` | `POST /oauth/revoke` | for a token you hold yourself |

Every session the client stores is bound to its client ID and tenant ID, so
several `GGIDClient`s can share the Keychain without seeing each other's tokens.

### Errors (`GGIDError`)

Typed, `Equatable`, `Sendable`. The server's error codes are mapped, not
string-matched on HTTP status:

`invalidCredentials(remainingAttempts:)`, `rateLimited(retryAfter:)`,
`accountLocked(retryAfter:)`, `invalidMFACode`, `authTicketRejected`,
`alreadyExists`, `weakPassword`, `registrationDisabled`,
`emailDomainNotAllowed`, `passwordGrant` (client not allowed that grant),
`clientRejected`, `sessionExpired`, `invalidState`, `network(underlying:)`,
`storage(underlying:)`, `invalidResponse`, `invalidInput(message:)`,
`invalidRequest(description:)`, `serverError(status:requestID:)`,
`featureUnavailable(String)`, `invalidConfiguration(String)`.

`retryAfter` honours `Retry-After` (delta-seconds or HTTP-date) and the
body's `retry_after`.

### Session storage

`KeychainSessionStore` (default) stores the session as one JSON item in the
Keychain (`kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`, service
`dev.ggid.sdk.swift.session`, account `"<clientID>.<tenantID>"`). Pass
`sessionStore: InMemorySessionStore()` for tests, or your own
`SessionStoring` type (e.g. an encrypted database).

### Transport

`URLSessionTransport` by default. Implement `HTTPTransport`
(`send(_:) async throws -> HTTPResponse`) to stub the network in tests or to
route requests through your own stack.

## Tests

```sh
swift test --filter GGIDClientTests   # 71 unit tests, no network
```

### End-to-end against a deployment

`GGIDClientE2E` is a live suite; it is skipped unless configured:

```sh
export GGID_E2E_ISSUER=https://auth.ggid.dev
export GGID_E2E_TENANT_ID=<tenant>
export GGID_E2E_CLIENT_ID=<client>
export GGID_E2E_FLOW=authorizationCode          # or passwordGrant
export GGID_E2E_REDIRECT_URI=<registered redirect URI>   # code flow only
export GGID_E2E_USERNAME=<user> GGID_E2E_PASSWORD=<password>
export GGID_E2E_MFA_CODE=<current TOTP>        # only for an MFA account
export GGID_E2E_ALLOW_SIGNUP=1                 # opt in: creates a throwaway account
swift test --filter GGIDClientE2E
```

It covers sign-in (MFA and consent when the account triggers them), profile,
refresh, refresh-token rotation, sign-out and sign-up. Sign-in and refresh
are rate limited per source address (5 attempts / 5 min), so run it against
one account at a time.

#### Results on `https://auth.ggid.dev` (2026-12-08)

| Check | Authorization code + PKCE (`gcid_7UHU…`, "VirtualCourt iOS") | Password grant (`gcid-console`) |
|---|---|---|
| Sign-in | pass - access (900 s), refresh, ID token | pass - access (900 s), refresh |
| Profile | pass - `sub`, `email`, `tenant_id` | pass - `sub`, `tenant_id`; the server returns no `email` for this grant |
| Refresh | pass, token rotated | pass, token rotated |
| Rotated refresh token replayed | pass - `400 invalid_grant` | pass - `400 invalid_grant` |
| Sign-out: access token revoked | pass | pass |
| Sign-out: refresh token revoked | **fails on this deployment** - `/oauth/revoke` answers `401 invalid_client` and the token still refreshes afterwards | **same** |

The refresh-token revocation gap is a **server** defect (the revoke handler
only recognises refresh tokens kept in Redis, not the ones issued by the
OAuth service) and is fixed in `services/oauth/internal/service/token_revocation.go`
in the same change as this SDK; the E2E test stays red until that fix is
deployed, by design.

## Limitations

- No browser-based / system-browser sign-in (ASWebAuthenticationSession) and
  no custom URL scheme handling; both flows here verify credentials in-app.
- No ID-token signature validation: the SDK sends a nonce, parses the ID
  token's claims and refuses a token whose `nonce` differs, but does not
  verify the signature against the JWKS or check `at_hash`.
- No device flow, client-credentials or mTLS client auth.
- Only one tenant per client instance; create one `GGIDClient` per tenant.
