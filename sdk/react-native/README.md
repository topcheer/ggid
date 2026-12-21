# @ggid/react-native

GGID sign-in SDK for **bare React Native** (peer `react-native >= 0.72`, written for
RN 0.88 / Hermes, no Expo).
Hosted sign-in, social connectors, Sign in with Apple and password sign-in over the
authorization-code flow with PKCE, a Keychain-backed session with rotating refresh
tokens, profile lookup, sign-out with token revocation and account deletion.

The request shapes and error codes mirror the production Swift SDK
(`sdk/swift/Sources/GGIDClient`); the server contract is the same.

## Install

```bash
npm install @ggid/react-native react-native-keychain react-native-inappbrowser-reborn @invertase/react-native-apple-authentication react-native-get-random-values
cd ios && pod install
```

Peers (Metro resolves every literal `require` when it bundles, so the default adapters need
their packages installed - these are the package's `peerDependencies`):

| Package | What it provides |
| --- | --- |
| `react` (>= 17) | The `useGGIDAuth` hook. |
| `react-native-keychain` | Persistent session storage (`AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY`). In Node/jest without it the session lives in memory (the SDK warns once). |
| `react-native-inappbrowser-reborn` (>= 3.7) | The browser session for hosted / connector sign-in and the Apple redirect hop: `InAppBrowser.openAuth(url, redirectUri, options)` (Android Custom Tabs, iOS `ASWebAuthenticationSession`). |
| `@invertase/react-native-apple-authentication` | The native "Sign in with Apple" sheet. |
| `react-native-get-random-values` | Secure random bytes on Hermes (PKCE verifiers, `state`, `nonce`). The app imports it once at the top of its entry file (`import 'react-native-get-random-values'`); the SDK reads `globalThis.crypto` and never loads the polyfill itself. Without it: `invalid_configuration`, or pass `deps.crypto`. |

Without `react-native-inappbrowser-reborn` the SDK falls back to React Native's `Linking`
(the system browser plus the `url` event, which cannot observe dismissal); without either a
hosted sign-in is `social_sign_in_unavailable`. `react-native-app-auth` is not supported.

**Use one `GGIDClient` per app** (a module-level `const ggid = new GGIDClient(...)`). Refreshes
and sign-outs are single-flight across instances as a safety net, but one instance keeps the
session, the pending sign-in attempt and the hooks in one place.

## Configure

```ts
import { GGIDClient } from '@ggid/react-native';

export const ggid = new GGIDClient({
  issuer: 'https://auth.ggid.dev',
  clientId: '<your-oauth-client-id>',            // a public client with PKCE
  tenantId: '332f0d75-66df-48c5-8bb7-a50dc04e3962',
  redirectUri: 'gg.ai.chat:/oauth/callback',       // registered exactly like this
  scopes: ['openid', 'profile', 'email', 'offline_access'],
  locale: 'en',
});
```

| Option | Default | Notes |
| --- | --- | --- |
| `issuer` | `https://auth.ggid.dev` | `https` only (except `http://localhost`). |
| `clientId` | - | Required. |
| `tenantId` | `332f0d75-66df-48c5-8bb7-a50dc04e3962` | Sent as `X-Tenant-ID` on every request. |
| `redirectUri` | - | Required. Custom schemes must be reverse-DNS, lowercase (`gg.ai.chat:/oauth/callback`). Sent to the server exactly as registered (single slash). |
| `redirectScheme` | derived from `redirectUri` | What the browser comes back to. |
| `scopes` | `openid profile email offline_access` | Space-free tokens. |
| `locale` | `en` | `Accept-Language` for server-side messages. |
| `automaticallyApproveConsent` | `true` | See "Consent and account choice". Consent only - not the Apple account choice. |
| `authorizeRedirect` | `'browser'` | How the authorize redirect after the Sign in with Apple sheet, the password sign-in's ticket (and a consent approval) is followed. `'api'`: asked of the authorize endpoint with `response_mode=json`, JSON answer, no browser - the service has to know the mode. See "Consent and account choice" and "Password sign-in". |
| `accountChoice` | `'prompt'` | A first Sign in with Apple for an unknown Apple Account: `'prompt'` throws `account_choice_required` for the app to settle; `'create'` creates the account without asking. See "Consent and account choice". |
| `fetchTimeoutMs` | `20000` | Timeout of every request. `0` disables it. |
| `refreshTimeoutMs` | `0` | Timeout of the token refresh alone. `0` - none (the default): a refresh that gives up is not safely retryable - see "Configure". |
| `endpoints` | the GGID paths | Override individual paths. |

Every request carries `X-Tenant-ID`, `Accept-Language`, `User-Agent: ggid-react-native-sdk/0.1.0`
and `Accept: application/json`; authenticated calls add `Authorization: Bearer <access token>`.
A request that outlives `fetchTimeoutMs` fails as `network_error` ("The request timed out after
N ms") - the stored session is kept, so the next call can retry.

The token refresh is the exception and has no timeout by default (`refreshTimeoutMs: 0`). The server
rotates the refresh token on first use and - with no grace period yet - refuses a second use of the
old one as a replay, which revokes the whole token family. A refresh that gave up may therefore have
rotated server-side already, and the next refresh fails as `session_expired`. Set `refreshTimeoutMs`
only where the network layer needs a bound, and read a `network_error` from `validSession()` /
`refresh()` as "the session may be lost on the next call", not as a plain retry.

## Use

```ts
// 1. Sign in - hosted page in the browser session. `null` when the person dismissed it.
const session = await ggid.hostedSignIn();

// or a connector the tenant enabled
const connectors = await ggid.socialConnectors();
await ggid.signInWithConnector(connectors[0]);

// or Sign in with Apple (native sheet, browser flow as fallback)
await ggid.signInWithApple();

// or username + password - the hosted page's form without a browser (simulator, automation);
// no browser at all with authorizeRedirect: 'api'. See "Password sign-in" for mfa_required / consent_required.
await ggid.signInWithPassword({ username: 'ada', password: '...' });

// 2. Hand the ID token to your backend (it is a ggid RS256 JWT, lifetime 1 h)
const idToken = await ggid.getIdToken();   // refreshes when inside the 60 s window

// 3. Profile
const profile = await ggid.userProfile();  // { sub, username, name, email, emailVerified, roles, permissions, picture }

// 4. Later
await ggid.restore();                      // the stored session, without network
await ggid.validSession();                 // refreshes if needed
await ggid.signOut();                      // revokes refresh + access token, clears the store, never throws
```

`signOut()` lets a refresh that is in flight finish first (for at most `fetchTimeoutMs`, or 60 s
`SIGN_OUT_WAIT_CEILING_MS` when `fetchTimeoutMs` is `0`), so it
revokes the tokens that are current. A refresh that outlives that wait, or starts while the
sign-out is still revoking, cannot bring the session back: it ends as `session_expired`, its answer
is not stored, and tokens it minted are revoked. `clearSession()` and `deleteAccount()` end a
refresh in flight the same way.

React:

```tsx
const auth = useGGIDAuth(ggid);
// auth.session, auth.loading, auth.error, auth.isAuthenticated
// auth.signIn(), auth.signInWith(connector), auth.signInWithApple(), auth.refresh(), auth.signOut()
// auth.signInWithPassword({ username, password }), auth.verifyMFA(challenge, code)
```

Deep-link callbacks you receive yourself (`Linking.addEventListener('url', ...)`) are
completed with `ggid.completeSignIn(url)` - it verifies `state`, exchanges the code and
checks the ID token's `nonce` against the attempt the last `signIn*` opened. iOS may hand the
callback back as `gg.ai.chat:/oauth/callback`, `gg.ai.chat://oauth/callback` or
`gg.ai.chat:///oauth/callback`: the SDK always *sends* the registered single-slash spelling and
*accepts* all three when it parses a callback (as does its own Linking fallback).

### Token bridge for ggcode services

Bare-RN apps exchange the ggid **idToken** for a ggcode token on their backend:

```ts
// app -> your backend (burrow). Never call this with the idToken from the device
// unless the bridge is meant to be public; the server holds nothing secret here
// because the idToken is audience-bound to your client.
await fetch('https://auth.ggcode.dev/auth/token', {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({
    idToken,                        // ggid RS256 JWT, 1 h, nonce bound to this sign-in
    bundleId: 'ai.gg.chat',         // iOS bundle id / Android package name
    deviceId: device.id,            // stable per install
    deviceName: device.name,        // e.g. "Ada's iPhone"
    deviceModel: device.model,      // e.g. "iPhone16,1"
    platform: 'ios',                // 'ios' | 'android'
  }),
});
```

The backend verifies the idToken (JWKS at `https://auth.ggid.dev/.well-known/jwks.json`,
discovery at `/.well-known/openid-configuration`; `aud` = your client id, `iss` = the issuer)
and returns its own session.

## Password sign-in (simulator and automation)

`signInWithPassword` is the hosted login page's own form without a browser: the
device-independent sign-in for the iOS Simulator (no Sign in with Apple there), UI tests and
CI. It mirrors the Swift SDK's `signIn(username:password:)` and `../INTERFACE_SPEC.md` §1.3:

```
POST /api/v1/auth/verify   {username, password, tenant_id, mfa_code?}      -> auth_ticket (one-time, 60 s)
GET  /oauth/authorize?...PKCE S256...&auth_ticket=...                   -> code (or consent_required)
POST /oauth/token           grant_type=authorization_code + code_verifier  -> access / refresh / id_token
```

```ts
try {
  const session = await ggid.signInWithPassword({ username: 'ada', password: '...' });
} catch (error) {
  if (!(error instanceof GGIDError)) throw error;
  switch (error.code) {
    case 'mfa_required':                                    // the account has a second factor: ask for the code
      await ggid.verifyMFA(error.mfaChallenge, '123456');  // { username, enrollmentRequired, methods, attempt }
      break;
    case 'consent_required':                               // this account's first sign-in on this client
      await ggid.approveConsent(error.consent);            // see "Consent and account choice"
      break;
    case 'password_change_required':
      showPasswordChange(error.userId);
      break;
    case 'auth_ticket_rejected':                          // the 60 s ticket expired or was refused: sign in again
    case 'email_not_verified':
    case 'invalid_credentials':                           // error.remainingAttempts, when the server named it
    case 'account_locked':                                // error.retryAfterSeconds
      break;
  }
}
```

- `username` is the account's username **or** its e-mail address; the server takes either.
  `verifyMFA(challenge, code)` takes the challenge the `mfa_required` error carried
  (`error.mfaChallenge`) and runs the sign-in again with `mfa_code` and the password still
  pending in memory - a code the server refuses comes back as `mfa_required` again (status
  401), so the app asks once more. The password lives in the client instance for that one
  purpose: it is never written to the store, never put on an error, and gone once the
  sign-in ends.
- `authorizeRedirect` is honoured exactly as for Sign in with Apple. `'api'` (what the ggai
  apps use) asks the authorize endpoint with `response_mode=json` and never opens a browser:
  the whole sign-in is three requests. `'browser'` (the default) opens the authorize URL with
  the ticket in the browser session, which the service answers with the redirect - and a
  consent page where one is needed. Consent follows the same rule as everywhere else:
  followed with `automaticallyApproveConsent` (the default); with it `off` the call throws
  `consent_required` carrying `error.consent`, finished with `approveConsent(consent)`. An
  account's **first** sign-in on a client that requests `offline_access` (the default scopes
  do) answers `consent_required` once - approve it once (`approveConsent`, or
  `automaticallyApproveConsent`); the server remembers the grant for that account and client.
- The ticket is single-use and lives **60 s**. A slow or retried authorize step is
  `auth_ticket_rejected` - verify again (call `signInWithPassword` again) rather than
  retrying the authorize request. The same code covers a code refused at the token endpoint.
- **Credentials belong in test code or local configuration, never in a shipped bundle.** The
  SDK offers no developer login screen. An app that needs a password field on a simulator
  build gates it behind a build-time switch that the App Store archive compiles out, and
  keeps the password in an uncommitted local file or a CI secret (`~/.secrets/ggid/<app>.json`
  with mode 600, or an environment variable handed to the test runner). Nothing here changes
  what people signing in with Apple see.

## Native checklist

### iOS (`ios/<App>/Info.plist`)

Register the redirect scheme as a URL type. The scheme is the part before `:` and must be
reverse-DNS and lowercase (`gg.ai.chat`), exactly as registered for the OAuth client:

```xml
<key>CFBundleURLTypes</key>
<array>
  <dict>
    <key>CFBundleURLName</key>
    <string>dev.ggid.sdk.rn.callback</string>
    <key>CFBundleURLSchemes</key>
    <array>
      <string>gg.ai.chat</string>
    </array>
  </dict>
</array>
```

- **Keychain**: nothing to declare for `react-native-keychain` itself; the item is stored
  `AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY` under service `dev.ggid.sdk.rn.session`,
  account `<clientId>.<tenantId>`. Add the Keychain Sharing entitlement only when an
  extension must share the session (pass `accessGroup` to `createKeychainStore`).
- **Sign in with Apple**: enable the capability (`com.apple.developer.applesignin`) for the
  bundle id; the client id the service expects is configured tenant-side, not in the app.
- **Browser session**: `react-native-inappbrowser-reborn` needs no plist entry beyond the URL
  type above. The SDK calls `InAppBrowser.openAuth(url, redirectUri, { showTitle: false,
  enableUrlBarHiding: true, enableDefaultShare: false, dismissButtonStyle: 'cancel' })` with the
  full registered redirect URI, reads the scheme from it (`ASWebAuthenticationSession`), maps
  `success` to the callback URL and `cancel` / `dismiss` to `null`, and calls `closeAuth()`
  afterwards (the result resolves when the redirect arrives, but iOS sometimes leaves the sheet up).
- App Transport Security: the issuer is `https`; no exception needed.

### Android (`android/app/src/main/AndroidManifest.xml`)

```xml
<activity android:name=".MainActivity" android:launchMode="singleTask" ...>
  <intent-filter>
    <action android:name="android.intent.action.VIEW" />
    <category android:name="android.intent.category.DEFAULT" />
    <category android:name="android.intent.category.BROWSABLE" />
    <data android:scheme="gg.ai.chat" />
  </intent-filter>
</activity>
```

- `launchMode="singleTask"` so the callback lands on the existing instance (`Linking` `url` event).
- The scheme must match `redirectUri` exactly and be registered for the OAuth client.
- `react-native-inappbrowser-reborn` needs `android:launchMode="singleTask"` and the
  `package` attribute of `<manifest>` set to your application id (Custom Tabs return
  through the same activity).
- Encrypted storage: `react-native-keychain` uses the Android Keystore; no extra setup.

## What the SDK sends

| Call | Request |
| --- | --- |
| Hosted sign-in | `GET {issuer}/oauth/authorize?response_type=code&client_id&redirect_uri&scope&state&nonce&code_challenge&code_challenge_method=S256` opened in the browser session; the callback `redirectUri?code&state` is exchanged at `POST /oauth/token` (form) |
| Password sign-in | `POST /api/v1/auth/verify` JSON: `{username, password, tenant_id, mfa_code?}` -> `{auth_ticket}`; then `GET {issuer}/oauth/authorize?...&auth_ticket=...` followed as the Sign in with Apple redirect is (`'api'`: `response_mode=json`; `'browser'`: the browser session); `POST /oauth/token` |
| Connector sign-in | `GET {issuer}/api/v1/auth/social/{provider}?redirect_uri&tenant_id&client_id&code_challenge&code_challenge_method=S256&scope&state&nonce` |
| Token exchange | `POST /oauth/token` `application/x-www-form-urlencoded`: `grant_type=authorization_code&code&redirect_uri&client_id&code_verifier` |
| Refresh | `POST /oauth/token` form: `grant_type=refresh_token&refresh_token&client_id&scope` (the granted scopes, named) |
| Sign out | `POST /oauth/revoke` form: `token&token_type_hint=refresh_token&client_id`, then the same with `token_type_hint=access_token` |
| Profile | `GET /api/v1/oauth/userinfo` (Bearer); `GET /api/v1/auth/me` for a social session the former refuses |
| Connectors | `GET /api/v1/auth/social/connectors?client_id` |
| Sign in with Apple | `POST /api/v1/auth/social/apple/native` JSON: `{code, client_id, redirect_uri, code_challenge, code_challenge_method: "S256", state, nonce, user?: {first_name, last_name}, scope}`; the `redirect` it answers is opened in the browser session and completes like hosted sign-in. An unknown Apple Account answers `account_choice` → `account_choice_required` |
| Account choice | `POST /api/v1/auth/social/provision` JSON: `{state, action: "create"}` or `{state, action: "bind", username, password, mfa_code?}`; the `redirect` it answers completes like hosted sign-in |
| Account deletion | `POST /api/v1/auth/account/delete` JSON (Bearer): `{confirm: "DELETE", password}` or `{confirm: "DELETE", apple_code, client_id}` |

Tokens: access token RS256 15 min, ID token 1 h, refresh token 30 days rotating (reuse
invalidates the whole family - `session_expired`). `validSession()` refreshes inside the
last 60 s of the access token's or the ID token's life; concurrent callers share one
request. The in-flight refresh is shared by every `GGIDClient` of the process that holds
the same refresh token, so two instances never rotate one token concurrently - still, one
instance per app is the recommendation.

## Errors

Every failure is a `GGIDError` with a stable `code` (plus `status`, `retryAfterSeconds`,
`requestId`, `cause`, and - where a code refers to something pending - `accountChoice`,
`consent`, `mfaChallenge`, `userId`, `remainingAttempts`):

`invalid_configuration` `invalid_client` `invalid_grant` `invalid_request` `invalid_state`
`invalid_nonce` `auth_ticket_rejected` `session_expired` `consent_required`
`account_choice_required` `social_sign_in_cancelled` `social_sign_in_failed`
`social_sign_in_unavailable` `apple_sign_in_unavailable` `network_error` `server_error`
`rate_limited` `unauthorized` `not_found` `decoding_error` `password_not_set`
`invalid_credentials` `invalid_mfa` `account_locked` `email_taken` `email_not_verified`
`mfa_required` `password_change_required` `reauthentication_required` `storage_error`

Notes:

- A code refused at the token endpoint (`invalid_grant`: expired, reused, PKCE or
  `redirect_uri` mismatch) is `auth_ticket_rejected` - sign in again.
- A refresh refused with 400 / 401 is `session_expired` and the stored session is cleared.
- 429 is `rate_limited` with `retryAfterSeconds` from `Retry-After`; 5xx is `server_error`.
- A request that outlives `fetchTimeoutMs` is `network_error`; the stored session is kept. The token
  refresh follows `refreshTimeoutMs` (none by default) - see "Configure" above.
- The hosted and connector flows resolve `null` when the person cancels (browser dismissed
  or the page answered `access_denied`).
- The account choice (`POST /api/v1/auth/social/provision`) answers with its own `error_code`;
  each is a `GGIDError.code` of the same name: `email_taken` (409), `invalid_credentials` (401),
  `invalid_mfa` (401), `account_locked` (423, with `retryAfterSeconds`), `email_not_verified` (403),
  `mfa_required` (403 - the bind needs the account's MFA code; `error.accountChoice` is the
  choice to settle again), plus `already_linked` (`social_sign_in_failed`), `password_not_set`
  and `invalid_state` (the choice expired).
- The password sign-in ("Password sign-in" above) maps the same way: `invalid_credentials`
  (401, with `remainingAttempts`), `account_locked` (423, with `retryAfterSeconds`),
  `email_not_verified` (403), `mfa_required` (403 - `error.mfaChallenge` is the challenge for
  `verifyMFA`; a refused code is `mfa_required` again, status 401), `password_change_required`
  (200 `must_change_password`, `error.userId`), and `auth_ticket_rejected` when the authorize
  step did not honour the ticket.

## Consent and account choice

- **Following the authorize redirect.** After the Sign in with Apple sheet the service answers
  `{redirect: /oauth/authorize?...&auth_ticket=...}`, whose redirect carries the code. By default
  (`authorizeRedirect: 'browser'`) the browser session opens it: a consent page renders where one
  is needed, and the browser shows on every sign-in. With `authorizeRedirect: 'api'` the SDK asks
  the authorize endpoint as an API client instead - `GET` with `Accept: application/json`, no
  browser at all - and the service answers the client's callback URL in JSON
  (`{"status":"authorized","redirect":"<redirectUri>?code=...&state=..."}`) when the request asks
  for it with `response_mode=json`, which the SDK adds; a 3xx `Location` is read as well where the
  runtime honours `redirect: 'manual'` (Node, browsers). React Native needs the JSON answer: its
  `fetch` follows every redirect and fails on a custom scheme.
- **Consent.** A connector sign-in that needs consent (`offline_access` is an extended scope)
  renders the consent page in the browser session; the person approves and the redirect carries
  the code. In `'api'` mode the endpoint answers `consent_required` instead, and
  `automaticallyApproveConsent` (default `true`) follows the `consent_url` the same way - the
  Sign in with Apple sheet was the person's consent to this app. With it `off` the call throws
  `GGIDError('consent_required')`, `error.consent` carries `{ consentUrl, clientId?, clientName?,
  requestedScopes, state, attempt }`, and `approveConsent(consent)` finishes after the app's own
  consent screen. A consent approval that is asked for consent again is `decoding_error`; a page
  instead of JSON is the hosted login page - `auth_ticket_rejected`.
- Sign in with Apple for an Apple Account that belongs to no account yet: by default
  (`accountChoice: 'prompt'`) the call throws `GGIDError('account_choice_required')` and
  `error.accountChoice` carries `{ state, email?, name?, expiresIn, attempt }`. The app
  asks the person and settles it:

  ```ts
  try {
    await ggid.signInWithApple();
  } catch (error) {
    if (error instanceof GGIDError && error.code === 'account_choice_required') {
      const choice = error.accountChoice;             // { state, email?, name?, expiresIn, attempt }
      // "Create an account" - the attempt rides on the choice
      await ggid.resolveAccountChoice(choice, { action: 'create' });
      // or "Use my existing account": the server reads mfa_code (mfaCode is accepted as a synonym)
      await ggid.resolveAccountChoice(choice, { action: 'bind', username: 'ada', password: '...', mfaCode: '123456' });
    }
  }
  ```

  A bind answers `mfa_required` when the account needs an MFA code and none was given -
  `error.accountChoice` is the same choice, settled again with the code. `invalid_credentials`,
  `account_locked`, `email_not_verified`, `email_taken`, `already_linked`, `password_not_set`
  and `invalid_state` (the choice expired: show the sheet again) come back as their own codes.
  With `accountChoice: 'create'` the SDK creates the account without asking (the 0.1.0 behaviour).

## Not in 0.1.0

- Backup codes; MFA enrolment (`enrollmentRequired` is reported, not enrolled), WebAuthn / LDAP
  second factors; password reset. Passing `mfa_code` works - for a bind, and after `signInWithPassword`.
- Sign-up (`POST /auth/register`)
- PAR / JAR, the device grant

## Development

```bash
npm run typecheck   # tsc --noEmit
npm test            # jest + ts-jest
npm run build       # dist/ - the published entry (package.json main/types point here)
```

The client is built from ports (`GGIDTransport`, `GGIDSessionStore`, `GGIDWebAuthSession`,
`GGIDAppleAuthSession`, `GGIDCrypto`); pass fakes through the second constructor argument
in tests - see `__tests__/helpers.ts`.

## License

Apache 2.0
