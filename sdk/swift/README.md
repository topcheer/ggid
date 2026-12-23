# GGIDClient - Swift SDK

Native client authentication for GGID on iOS 15+ / macOS 13+. SwiftPM,
Swift 6 language mode (strict concurrency), no third-party dependencies.

The SDK signs **end users** in without the hosted login page (credential
verification, the password grant, or a social connector in the system browser
sheet), handles MFA and consent, refreshes and revokes tokens, and keeps the
session in the Keychain. It is the Swift counterpart of the resource-owner
flows in the other GGID SDKs (see `../INTERFACE_SPEC.md`).

A ready-made SwiftUI screen kit on top of this client - themes, provider
icons, sign-in options rendered per tenant - lives in `../swift-ui`
(iOS 17+ / macOS 15+; see its README).

> **Not in this SDK**: resource-server concerns (JWT/JWKS verification,
> permission checks, HTTP middleware). Only client authentication is covered.

## Requirements

| | |
|---|---|
| Swift toolchain | 6.0+ |
| Platforms | iOS 15+, macOS 13+ |
| Language mode | Swift 6 (`strict concurrency = complete`) |
| Dependencies | none (Foundation, Security, CryptoKit; AuthenticationServices for the browser sheet) |

### Server contract

The SDK is a thin client of these endpoints; they are the published contract
for every native app (Veridica's own iOS/macOS login uses the same ones), so
changes to paths or fields must be announced before they ship:

| Step | Request | Response |
|---|---|---|
| Verify | `POST /api/v1/auth/verify` `{username, password, tenant_id, mfa_code?}` + `X-Tenant-ID` | `200 {user_id, mfa_required, auth_ticket}`; `403` MFA required; `423` locked (`retry_after`); `429`; `401` |
| Authorize | `GET /oauth/authorize?...PKCE/state/nonce&auth_ticket=...` (redirect not followed) | `302` to the redirect URI with `code`; first authorization of a client: `200 {status: "consent_required", consent_url}` |
| Token | `POST /oauth/token` (`authorization_code` + `code_verifier`, or `refresh_token`) | access / refresh / ID token |
| Register | `POST /api/v1/auth/register` `{username, email, password, tenant_id}` | `201`; `409` taken; `400` policy |
| Social | `GET /api/v1/auth/social/connectors`; `GET /api/v1/auth/social/{provider}?client_id=&redirect_uri=&code_challenge=&tenant_id=` | `{connectors: [{id, name, provider, icon?}]}`; `302` to the provider, finally `302 <redirect_uri>?code=` |
| Social, native | `POST /api/v1/auth/social/apple/native` `{code, client_id, redirect_uri, code_challenge, code_challenge_method, scope, state, nonce, user?}` + `X-Tenant-ID` | `200 {redirect}` to `/oauth/authorize` (same continuation as above); first sign-in of an Apple Account: `200 {account_choice: {state, provider, email?, name?, expires_in}}`; `400 invalid_code`; `403 native_not_enabled` |
| Account choice | `POST /api/v1/auth/social/provision` `{state, action: "create" \| "bind" \| "adopt", username?, password?, mfa_code?}`; `adopt` sends no credentials but `Authorization: Bearer <anonymous user's access token>` | `200 {redirect}`; `403 {mfa_required: true}`; `401 invalid_credentials` / `invalid_mfa` (for `adopt`: a missing bearer, or one that is not an anonymous user's); `423` locked; `429`; `409 email_taken` / `already_linked` - each with a stable `error_code` beside the usual envelope |
| Account deletion | `POST /api/v1/auth/account/delete` `{confirm: "DELETE", password}` or `{confirm: "DELETE", apple_code, client_id}` with the session's access token | `200 {deleted: true}`; `401 password_verification_failed`; `400 password_not_set`; `401 apple_verification_failed`; `400 invalid_code`; `403 native_not_enabled` |
| Account routes | any authenticated `/api/v1/...` route with the session's access token (`/api/v1/auth/me`, `/api/v1/auth/logout`, ...) | the service's answer; management routes need an admin scope in the token (`403` otherwise) |

The Social and Account routes rows need **r260 or later** on the server. Before
it the social callback was not wired (a sign-in could not complete) and the
gateway refused a client-audience access token on every route but `/userinfo`
(`401 unauthenticated`). The SDK still starts the legacy token-in-fragment
flow against such a deployment; see *Social sign-in*.

The **Social, native** row and the `password_not_set` answer need **r266 or
later**. Against an older service `signInWithApple` finds no native endpoint
and falls back to the browser flow (see `appleSignInMode`).

The `adopt` action of the **Account choice** row needs **r279 or later** on the
server.

`auth_ticket` is single-use (the OAuth service deletes it atomically when the
code is issued) and valid for **60 s** - long enough for one round trip on a
weak mobile link. When it expires the SDK throws
`GGIDError.authTicketRejected`; verify again rather than retrying the authorize
call.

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

### Tagged releases

Releases are tagged `sdk/swift/vX.Y.Z` on the commit that carries them. To take
exactly a tagged build without cloning the repository's history (about 250 MB),
check the tag out sparsely. The tag in the example is the release this README
belongs to; for another release, name its tag:

```sh
git clone --depth 1 --branch sdk/swift/v0.2.1 --filter=blob:none --sparse \
    https://github.com/topcheer/ggid.git ggid-sdk
git -C ggid-sdk sparse-checkout set sdk/swift
```

`ggid-sdk/sdk/swift` is the local package. Copy it into the app repository (the
vendored form above), or keep the checkout next to the project and reference it
in place. With XcodeGen the two things to add to `project.yml` are the
`packages` entry and the `dependencies` item of the app target - here as a
complete minimal specification:

```yaml
name: MyApp
options:
  deploymentTarget:
    iOS: "17.0"
packages:
  GGIDClient:
    path: Vendor/ggid-sdk/sdk/swift
targets:
  MyApp:
    type: application
    platform: iOS
    sources: [MyApp]
    dependencies:
      - package: GGIDClient
```

To move to a later release, repeat the clone with the new tag.

A git submodule pinned to the tag works too (`git submodule add --depth 1`, then
`git -C <path> fetch --depth 1 origin tag sdk/swift/v0.1.0` and
`git checkout --detach sdk/swift/v0.1.0` inside it), but a fresh clone of the
app repository then downloads the full history to resolve that commit.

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

#### Password sign-in: the MFA branch and the error codes

`signIn(username:password:)` is also the **simulator and automation** path - it needs
no Sign in with Apple sheet and no browser, so it runs on the iOS Simulator and in UI
tests (the test account's credentials belong in test code or a local uncommitted file,
never in a shipped bundle; the SDK ships no developer login screen). Step by step
(`AuthorizationCodeFlow`):

1. `POST /api/v1/auth/verify` `{username, password, tenant_id, mfa_code?}` - the credential
   check the hosted login page performs; `username` is the account's username or its e-mail
   address. The answer is one of `200 {auth_ticket}` (a one-time ticket, valid for **60 s**),
   `200 {must_change_password: true, user_id}`, `403` "MFA required", `401` (wrong password,
   or a refused code) or `423` (locked).
2. `GET /oauth/authorize` with the ticket beside the PKCE `code_challenge`, `state` and
   `nonce` - the redirect is read, not followed. `200 {status: "consent_required",
   consent_url}` is a pending consent; a login page instead of the code means the ticket
   was not honoured.
3. `POST /oauth/token` with the code and the `code_verifier` - `.signedIn(Session)` with
   access, refresh and ID token.

What `signIn(username:password:)` and `verifyMFA(_:code:)` answer (`SignInResult`,
`GGIDClient.swift`):

| Case | Meaning | The app |
|---|---|---|
| `.signedIn(Session)` | done - the session is in the Keychain | nothing |
| `.mfaRequired(MFAChallenge)` | the password was right; the account has a second factor | ask for the code, then `verifyMFA(challenge, code:)` - the original sign-in again with `mfa_code`, answering the same cases |
| `.consentRequired(ConsentRequest)` | the account's first authorization of this client (a client that asks for `offline_access`) | `approveConsent(consent)` once; the server remembers the grant |
| `.passwordChangeRequired(userID)` | the password expired and must be changed | the password-change screen; no session |

`MFAChallenge` carries `username`, `enrollmentRequired` (`true` when the account has no
second factor yet and the service asks for one now) and `methods` (`["totp"]` where the
service named none); the password stays inside the challenge, which is what lets
`verifyMFA(_:code:)` re-run the sign-in without the app holding on to it. A code the service
refuses is thrown as `invalidMFACode` - ask again and call `verifyMFA` with the same
challenge. Inside `AuthorizationCodeFlow` the same steps are `VerifyOutcome` (`.ticket`,
`.mfaRequired`, `.passwordChangeRequired(userID:)`, `.failed(GGIDError)`) and
`AuthorizeOutcome` (`.code(code:state:)`, `.consentRequired(ConsentRequest)`,
`.ticketRejected`, `.failed(GGIDError)`).

Thrown rather than returned: `invalidCredentials(remainingAttempts:)` (401 - the attempts
left before the account locks), `invalidMFACode` (401 for a refused code),
`accountLocked(retryAfter:)` (423), `rateLimited(retryAfter:)` (429), and
`authTicketRejected` - `.ticketRejected` from the authorize step, or a code refused at the
token endpoint. An address the account has not verified yet answers `403` with
`code: email_verification_required`, which today surfaces as `invalidRequest(description:)`.
The ticket is **single-use** (the OAuth service deletes it when the code is issued) and lives
**60 s**: an expired or refused ticket is `authTicketRejected` - verify again rather than
retrying the authorize call.

### Social sign-in (Sign in with Apple, Google, enterprise SSO)

Social sign-in happens at the provider. For every connector the SDK opens the
provider's page in the system sheet (`ASWebAuthenticationSession`); Sign in with
Apple can also run in the system's own sheet (*below*). Either way it is an
authorization-code + PKCE
sign-in whose credential step happens at the provider: the callback carries a
`code`, the SDK exchanges it like the password flow, and the session has a
refresh token. `socialRedirectURI` is where the browser comes back to; it has
to be registered for the client like any other redirect URI. The app registers
its deep link as a URL type and sets it on the configuration:

```swift
var config = GGIDConfig.production(
    clientID: "gcid_...", tenantID: "...",
    flow: .authorizationCode(redirectURI: "https://app.example.com/oauth/callback"))
config.socialRedirectURI = "com.example.app:/oauth/callback"   // registered for the client

let client = try GGIDClient(config: config)

// Render only what the tenant offers: the hosted login page's connector list.
for connector in try await client.socialConnectors() {
    // connector.name "Google", connector.kind .google, connector.provider "google"
}

// An app that signs in from the system sheet asks for its own OAuth client:
// each connector then says whether that client may. Only `apple` can.
for connector in try await client.socialConnectors(clientID: "gcid_app") where connector.native == true {
    // the app's apple connector, once the tenant registered the app for it
}

// Opens the system browser sheet, waits for the callback, stores the session.
let session = try await client.signIn(with: connector)
print(session.signInProvider ?? "")   // "google" - where the session came from
print(session.refreshToken != nil)     // true: it refreshes like any other session
```

- Options render on demand: `socialConnectors()` returns only the connectors
  the tenant configured, `GGIDSocialProvider.isAvailable` hides Sign in with
  Apple off Apple devices, and `socialRedirectURI` left `nil` disables social
  sign-in entirely (`socialConnectors()` still works; `signIn(with:)` throws
  `socialSignInUnavailable`).
- `socialConnectors(clientID:)` asks the same listing for one OAuth client, and
  each connector's `native` then says whether that client may sign in with it
  from the system's own sheet. The field is absent without a client and on a
  service without it; nil reads as false, so a button appears only on `true`.
- Sign in with Apple needs the tenant's Apple connector in ggid; enterprise
  connectors (Okta, Entra ID, ...) need the tenant's IdP / SCIM configuration.
  The SDK does not configure any of that.
- Your own browser, in two halves: `socialSignInRequest(for:)` gives the URL to
  open, `completeSocialSignIn(_:request:)` turns the callback URL into a stored
  session. One request is one sign-in attempt, and the callback's `state` has
  to be its `state`:

  ```swift
  let request = try client.socialSignInRequest(for: connector)
  // Open request.url. When the app receives a URL that uses request.callbackURLScheme:
  let session = try await client.completeSocialSignIn(callbackURL, request: request)
  ```

- Your own browser object: conform to `GGIDWebAuthenticationSession`
  (`start(_:callbackURLScheme:) async throws -> URL`) and pass it as
  `session:`. Apps that already run a web session (passkey-capable web views,
  in-app browsers) use this; the default `AppleWebAuthenticationSession` needs
  nothing else.
- A service without the authorization-code social flow ignores `client_id` and
  ends with a token in the URL fragment instead. `completeSocialSignIn` accepts
  that callback too; the session then has no refresh token, and `userProfile()`
  reads `GET /api/v1/auth/me` for it because `/userinfo` rejects that token.
  `socialSignInURL(for:)` with `session(fromSocialCallback:)` start exactly
  that legacy hand-off.
- Errors: `socialSignInUnavailable`, `socialSignInCancelled`,
  `socialSignInFailed(code:description:)`, `invalidState` (the callback's
  `state` is not this request's), `invalidResponse` (neither a code nor a
  token in the callback), `authTicketRejected` (the code was refused at the
  token endpoint).

#### Sign in with Apple from the system sheet

On iOS and macOS Sign in with Apple should not send the person to a browser
page. `signInWithApple` shows the system sheet (`ASAuthorizationController`),
hands the authorization code to the native endpoint, and finishes the sign-in
the way the browser flow does - so the session has a refresh token:

```swift
switch try await client.signInWithApple() {
case .signedIn(let session):
    break

case .accountChoiceRequired(let choice):
    // First sign-in with this Apple Account. Show your own screen: create a
    // new account, keep the anonymous one the person is signed in with, or
    // sign in to an existing one to link it to.
    //   choice.email, choice.name: what Apple asserted, to show the person
    let outcome = try await client.resolveAccountChoice(choice, action: .create)
    // or, for a person signed in anonymously (see below):
    //   .adoptAnonymous(bearer: anonymousAccessToken)
    // or: .bind(username: "alice", password: "...", mfaCode: nil)

case .mfaRequired(let choice):
    // The account to link has a second factor: collect the code, answer again.
    let outcome = try await client.resolveAccountChoice(
        choice, action: .bind(username: "alice", password: "...", mfaCode: "123456"))

case .consentRequired(let consent):
    _ = try await client.approveConsent(consent)
}
```

- The app's part is the capability and the entitlement ("Sign in with Apple"
  on the App ID, `com.apple.developer.applesignin`); the service's part is the
  tenant's Apple connector with the app's Bundle ID registered for the client.
  Which Apple client the code is exchanged for is read from that
  registration by the client ID - the request cannot name another app's.
- `appleSignInMode`: `.nativeWithWebFallback` (the default) opens the Apple
  page in the browser sheet where the system sheet cannot run (no Apple
  Account on the device, a restriction) and where the service has no native
  endpoint (before r266, or a client not registered for it). `.nativeOnly`
  reports those as `socialSignInUnavailable`; `.webOnly` never shows the
  sheet. Dismissing the sheet is `socialSignInCancelled` and never falls back.
- The name comes with the first authorization only and is a display value; the
  account's address is whatever Apple puts in the ID token, never the app's
  `user` object.
- `signInWithApple(presentationAnchor:)` takes the window the sheet attaches
  to; `nil` uses the app's key window. For tests, `GGIDClient(init:)` takes a
  `nativeAuthorizationSession` that conforms to `GGIDNativeAuthorizationSession`
  (one `start(presentationAnchor:) async throws -> GGIDAppleSignInCredential`).
- `resolveAccountChoice` throws what the sign-in throws for the same
  mistake: `invalidCredentials`, `invalidMFACode`, `accountLocked(retryAfter:)`,
  `rateLimited(retryAfter:)`; plus `emailTaken` (the address belongs to another
  account - one that has not verified it, which signing in to links; or one that
  was deleted), `socialSignInFailed(code: "already_linked")` (the Apple Account
  is linked to another account) and `invalidState` (the choice expired).
- `.adoptAnonymous(bearer:)`: when the person is signed in **anonymously** -
  an account the app made itself with `POST /api/v1/auth/anonymous`
  (`{device_id, platform, client_id}` + `X-Tenant-ID`), called by the app
  directly, not wrapped by the SDK - and now signs in with Apple, pass that
  anonymous user's access token as `bearer`. The service attaches the Apple
  Account to the anonymous account, so what the person did while anonymous
  stays theirs, and the sign-in continues exactly like `create` (authorize
  redirect, code, PKCE exchange). The SDK sends the token in `Authorization`
  and nothing else with it: no `username` / `password` / `mfa_code`, and not
  the session the SDK may have stored. A missing bearer, or one that is not
  an anonymous user's, is `invalidCredentials`; `emailTaken` and
  `socialSignInFailed(code: "already_linked")` are thrown as for `create`.
- A first authorization of this client answers `.consentRequired`; the session
  `approveConsent` stores then has `signInProvider == "apple"` like any other.

#### Which sign-in options to render

Declare what this app offers; `signInOptions()` returns those of them the
tenant enables, and nothing else:

```swift
var config = GGIDConfig.production(clientID: "gcid_...", tenantID: "...",
    flow: .authorizationCode(redirectURI: "https://app.example.com/oauth/callback"))
config.socialRedirectURI = "com.example.app:/oauth/callback"
config.signInMethods = [.apple]          // this app offers Sign in with Apple only

for option in try await client.signInOptions() {
    switch option {
    case .password: break                     // username + password
    case .social(let connector): break        // connector.name, connector.kind
    }
}
```

`signInMethods` empty (the default) admits every method: `.password` plus each
connector. `GGIDSignInMethod` also names `.google`, `.microsoft`, `.github`,
`.gitlab` and `.enterprise` (a tenant's own SSO connectors).

#### Account deletion

```swift
// An account with a password: prove it with the password.
try await client.deleteAccount(password: "...")

// An account that a Sign in with Apple made and has no password: show the
// system sheet once more; the code it returns is the proof.
try await client.deleteAccount()
```

Both send `POST /api/v1/auth/account/delete` with the session's access token
and clear the stored session once the account is deleted. `session.signInProvider`
tells which account it is (`"apple"`). A password for an account that has none
answers `reauthenticationRequired` (the service's `password_not_set`), so the
call can be retried with the sheet; a wrong password is `invalidCredentials`,
and a sheet shown for another Apple Account than the account's own is
`socialSignInFailed(code: "apple_verification_failed")`.

Deleting removes what let the account sign in, its Sign in with Apple identity
too: signing in with the same Apple Account afterwards asks for the account
choice again, as the first time, and `create` makes a new account. The deletion
also gives up the account's address and name, which are unique in a tenant: the
service keeps a deleted account's profile, but from then on under a placeholder
address that names the account's own id. The new account carries the address
and a new subject; nothing of the deleted account comes back with it.
`emailTaken` remains the answer while another account holds the address.

### Methods

| Method | Endpoint | Notes |
|---|---|---|
| `signIn(username:password:) -> SignInResult` | see above | `.signedIn`, `.mfaRequired`, `.consentRequired`, `.passwordChangeRequired` |
| `verifyMFA(_:code:) -> SignInResult` | the sign-in endpoint again, with `mfa_code` | TOTP / email / backup codes |
| `approveConsent(_:) -> Session` | `GET consent.consentURL` (the server records the approval and redirects with the code), then the token exchange | |
| `signUp(username:email:password:) -> String` | `POST /api/v1/auth/register` | returns the user id; self-service only |
| `validSession() -> Session` | refresh when < 60 s left on the access token, or on the ID token when the session has one | single-flight across concurrent callers |
| `refresh() -> Session` | `POST /oauth/token` `grant_type=refresh_token` (+ `scope`: the ones the session was granted) | always rotates; old token becomes invalid |
| `userProfile() -> UserProfile` | `GET /api/v1/oauth/userinfo`; `GET /api/v1/auth/me` when that rejects the token | |
| `signOut() -> SignOutReport` | `POST /oauth/revoke` (refresh, then access) | never throws; the report says what the server revoked - `refreshTokenRevoked == false` on a deployment without the server fix below |
| `currentSession() -> Session?` / `clearSession()` | local | |
| `revoke(_:type:) -> Bool` | `POST /oauth/revoke` | for a token you hold yourself |
| `socialConnectors() -> [GGIDSocialConnector]` | `GET /api/v1/auth/social/connectors` | the options the tenant enabled |
| `socialConnectors(clientID:) -> [GGIDSocialConnector]` | the same, with `client_id` | each connector's `native`: whether that client may use the system sheet |
| `signIn(with:session:) -> Session` | `GET /api/v1/auth/social/{provider}` in a browser sheet, then the token exchange | authorization code + PKCE; see above |
| `signInWithApple(presentationAnchor:) -> GGIDAppleSignInOutcome` | the system sheet, `POST /api/v1/auth/social/apple/native`, then the continuation above | `.signedIn`, `.accountChoiceRequired`, `.mfaRequired`, `.consentRequired`; browser flow where the sheet cannot run |
| `resolveAccountChoice(_:action:) -> GGIDAppleSignInOutcome` | `POST /api/v1/auth/social/provision`, then the continuation above | answers a first sign-in's choice: `.create`, `.bind`, or `.adoptAnonymous(bearer:)` (the anonymous user's access token in `Authorization`) |
| `signInOptions() -> [GGIDSignInOption]` | `GET /api/v1/auth/social/connectors`, kept to `config.signInMethods` | what the sign-in screen may render |
| `deleteAccount(password:)` / `deleteAccount(presentationAnchor:)` | `POST /api/v1/auth/account/delete` with the access token | proof: the password, or a fresh Sign in with Apple authorization |
| `socialSignInRequest(for:) -> SocialSignInRequest` / `completeSocialSignIn(_:request:) -> Session` | same, in two halves | for apps that drive the browser themselves |
| `socialSignInURL(for:) -> URL` / `session(fromSocialCallback:) -> Session` | legacy hand-off: token in the callback fragment | no refresh token |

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
`featureUnavailable(String)`, `invalidConfiguration(String)`,
`socialSignInUnavailable`, `socialSignInCancelled`,
`socialSignInFailed(code:description:)`, `appleSignInUnavailable` (the system
"Sign in with Apple" sheet could not run - `signInWithApple` falls back to the
browser flow on it), `emailTaken`, `reauthenticationRequired`.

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

### Replacing a hand-written client

| What the app does itself today | With the SDK |
|---|---|
| `POST /api/v1/auth/verify`, then `GET /oauth/authorize` with the ticket (redirect not followed), then `POST /oauth/token` | `signIn(username:password:)` - one call; the result says whether MFA or consent is still needed |
| a second verify with `mfa_code` | `verifyMFA(_:code:)` |
| `POST /oauth/token` with `grant_type=refresh_token` | `validSession()` (refreshes only when about to expire; concurrent callers share one request) or `refresh()` |
| `POST /oauth/revoke` for the refresh token, then the access token | `signOut() -> SignOutReport` |
| `GET /api/v1/oauth/userinfo` | `userProfile()` |
| `GET /api/v1/auth/social/connectors` and the provider round trip | `socialConnectors()`, `signIn(with:session:)` |
| mapping server error codes to messages | `GGIDError` (typed; carries `remainingAttempts` and `retryAfter`) |

Sessions written by the old client do not have to be dropped: `Session` has a
public initializer, so a `SessionStoring` type that reads the old storage can
hand them to `GGIDClient(config:sessionStore:transport:)`.

## Tests

```sh
swift test --filter GGIDClientTests   # 132 unit tests, no network
swift test --filter GGIDClientE2E     # live suite, see below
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

`NativeAppleEndToEndTests` in the same suite runs the native Sign in with Apple
with the sheet alone replaced: the code the platform's sheet would return
comes from the environment, good for one request and for a few minutes:

```sh
export GGID_E2E_APPLE_REDIRECT_URI=<registered for the client>
export GGID_E2E_APPLE_CODE=<code the sheet returned>
export GGID_E2E_APPLE_EXPECT=known|choice        # what the service answers first
export GGID_E2E_APPLE_DELETE_CODE=<second code>  # delete the account afterwards
export GGID_E2E_APPLE_AGAIN_CODE=<third code>   # ...and sign up again after the deletion
swift test --filter NativeAppleEndToEndTests
```

The tenant's Apple connector must name the client's App ID in `native_apps`.

#### Sign in with Apple on the local end-to-end run (r266, 2026-12-11)

The r266 auth service and gateway built from this repository, an Apple
stand-in in place of `appleid.apple.com`, and this SDK over `URLSession`
to the local gateway:

| Path | Result |
|---|---|
| known account | `signInWithApple` -> `.signedIn`: refresh token present, `signInProvider == "apple"`, `userProfile()` answered, sign-out revoked both tokens |
| first sign-in | `.accountChoiceRequired` -> `resolveAccountChoice(.create)` -> `.consentRequired` -> `approveConsent` -> `.signedIn` |
| made-up code | `socialSignInFailed(code: "invalid_code")`; the browser flow is not started |
| client not registered for native sign-in | `403 native_not_enabled` (through the gateway), read as `socialSignInUnavailable` in `.nativeOnly` |
| account without a password | `deleteAccount()` with a second code from the sheet: `200`, session cleared |
| the same Apple Account afterwards | `account_choice` again - the deleted account is not signed in to. `create` answered `email_taken` on the first run (see *Account deletion*); with the deletion giving up the address and the name, the re-run the same day (`GGID_E2E_APPLE_AGAIN_CODE`) went `create` -> `consentRequired` -> `.signedIn`, as a new subject |

Three defects were found this way before any device ran the flow: the
connector read the first authorization's name from the wrong shape, the
consent step dropped the sign-in provider, and a deleted account signed back
in through its identity. The `email_taken` in the last row was the fourth
thing it showed - the deleted account kept its address - and is fixed since
(see *Account deletion*).

#### Results on `https://auth.ggid.dev` (2026-12-08)

| Check | Authorization code + PKCE (`gcid_7UHU…`, "VirtualCourt iOS") | Password grant (`gcid-console`) |
|---|---|---|
| Sign-in | pass - access (900 s), refresh, ID token | pass - access (900 s), refresh |
| Profile | pass - `sub`, `email`, `tenant_id` | pass - `sub`, `tenant_id`; the server returns no `email` for this grant |
| Refresh | pass, token rotated | pass, token rotated |
| Rotated refresh token replayed | pass - `400 invalid_grant` | pass - `400 invalid_grant` |
| Sign-out: access token revoked | pass | pass |
| Sign-out: refresh token revoked | **fails before r259** - `/oauth/revoke` answers `401 invalid_client` and the token still refreshes afterwards; **passes once r259 is deployed** | **same** |

The refresh-token revocation gap is a **server** defect: the public-client
gate at `/oauth/revoke` only recognises refresh tokens kept in Redis, so a
 live OAuth-issued token gets `401 invalid_client` and still refreshes
 afterwards. There was no client-side way around it - the SDK also probed
 `POST /api/v1/auth/logout` (which does revoke OAuth-issued tokens), but the
 gateway answered `401 unauthenticated` for a client-audience access token on
 that route until r260 - so `signOut()` reported `refreshTokenRevoked == false`
 and nothing else. Treat that as "signed out locally; the refresh token outlives
 this device until it expires (30 days)" and say so in the UI. The fix (accept
 the token store's records as proof of possession, cascade by the client
 row's UUID) is in `services/oauth/internal/service/token_revocation.go` in
 the same change as this SDK. It reached `https://auth.ggid.dev` with the r259
 rollout on 2026-12-08: re-running `testSignInRefreshProfileSignOut` with the
 same throwaway account then reports `refresh revoked=true` and the replayed
 refresh token is refused with `400 invalid_grant`. On a deployment that does
 not carry the fix the E2E test stays red, by design.

#### r260 on `https://auth.ggid.dev` (2026-12-09)

r260 makes the gateway accept a client-audience access token on every
authenticated route, so an app can use its session's token on its own account
routes, and it wires the social sign-in callback. The same requests were run
before the rollout (r259) and after it, with a token minted through
`authorization_code` + PKCE (`aud` = the client ID):

| Request with the app's access token | r259 | r260 |
|---|---|---|
| `GET /api/v1/auth/me`, `/api/v1/auth/profile`, `/api/v1/auth/sessions` | `401` | `200` |
| `GET /api/v1/oauth/userinfo` | `200` | `200` |
| `GET /api/v1/users` (management route, no admin scope in the token) | `401` | `403` |
| the ID token as a bearer token | `401` | `401` |
| `POST /api/v1/auth/logout` | `401` | `200`; the token is refused afterwards |
| a `client_credentials` token (no user) on `/api/v1/auth/me` | not measured | `401` - outside `/userinfo` the rule is for user access tokens only |

Social sign-in with the tenant's Google connector enabled:

| Check | r259 | r260 |
|---|---|---|
| `redirect_uri` outside the allowlist at `GET /api/v1/auth/social/google` | `302` to the provider - the check was dead code | `400 redirect_uri not allowed` |
| `GET /api/v1/auth/social/google/callback` | served by the start endpoint: the callback handler was never wired | served by the callback handler - unknown or reused `state` `400`, a forged `code` `502 failed to exchange authorization code` |
| the `redirect_uri` the provider is sent | the auth service's own callback | same |

Not exercised on the deployment: a complete Google sign-in with a real
Google account, i.e. the landing on the client's registered redirect URI and
the session with its refresh token. That half is covered by the service's
handler tests with a scripted provider.

#### The ID token after a refresh (fixed in r265, 2026-12-11)

An app whose backend goes by the ID token saw its requests refused about an
hour after sign-in - `ID token ... token is expired` - although the access
token went on refreshing. Two defects, one on each side:

- **Server (`services/oauth/internal/service/grant_refresh.go`).** A refresh
  request without a `scope` parameter was read as "no scope". The refreshed
  access token carried none, `openid` had left the grant so no ID token was
  issued (OIDC Core §12), and the rotated refresh token remembered the empty
  list. The ID token from the sign-in was all the session had, and it lives
  one hour. RFC 6749 §6: an omitted scope is the scope originally granted.
  The server reads it that way from r265 on.
- **SDK.** `validSession()` and `refresh()` look at the ID token's own `exp`
  as well as at the access token's, and the refresh request names the scopes
  the session was granted, so `openid` is asked for by name.

An app on this SDK recovers at the next refresh even against a server that
still has the old reading, because the request names the scopes. An app on an
older build needs the server fix, and for sessions that were already refreshed
under the old reading a new sign-in as well; every session started after the
rollout keeps a fresh ID token for as long as it refreshes.

## Limitations

- No hosted-login page in a web view: credentials are verified in-app, and only
  social sign-in opens a browser sheet (no custom-tab or in-app-webview
  fallback for the hosted page itself).
- No passkey assertion in the SDK: the UI kit renders a passkey tile and hands
  the `ASAuthorization` request to the app (`GGIDAuthController.onPasskey`).
- No ID-token signature validation: the SDK sends a nonce, parses the ID
  token's claims and refuses a token whose `nonce` differs, but does not
  verify the signature against the JWKS or check `at_hash`.
- No device flow, client-credentials or mTLS client auth.
- Only one tenant per client instance; create one `GGIDClient` per tenant.
