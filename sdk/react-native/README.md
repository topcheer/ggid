# @ggid/react-native

GGID sign-in SDK for **bare React Native** (peer `react-native >= 0.72`, written for
RN 0.88 / Hermes, no Expo).
Hosted sign-in, social connectors and Sign in with Apple over the authorization-code
flow with PKCE, a Keychain-backed session with rotating refresh tokens, profile
lookup, sign-out with token revocation and account deletion.

The request shapes and error codes mirror the production Swift SDK
(`sdk/swift/Sources/GGIDClient`); the server contract is the same.

## Install

```bash
npm install @ggid/react-native react-native-keychain react-native-inappbrowser-reborn @invertase/react-native-apple-authentication react-native-get-random-values
cd ios && pod install
```

Peers (Metro resolves every literal `require` when it bundles, so the default adapters need
their packages installed - the four below are the package's `peerDependencies`):

| Package | What it provides |
| --- | --- |
| `react-native-keychain` | Persistent session storage (`AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY`). In Node/jest without it the session lives in memory (the SDK warns once). |
| `react-native-inappbrowser-reborn` | The browser session for hosted / connector sign-in and the Apple redirect hop (`openAuthSessionAsync`). |
| `@invertase/react-native-apple-authentication` | The native "Sign in with Apple" sheet. |
| `react-native-get-random-values` | Secure random bytes on Hermes (PKCE verifiers, `state`, `nonce`). The app imports it once at the top of its entry file (`import 'react-native-get-random-values'`); the SDK reads `globalThis.crypto` and never loads the polyfill itself. Without it: `invalid_configuration`, or pass `deps.crypto`. |

`react-native-app-auth` is not required by the SDK: to use it instead of the in-app browser,
inject it - `createWebAuthSession({ appAuth: require('react-native-app-auth'), prefer: 'app-auth' })`
and pass the result as `deps.webAuth`.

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
| `redirectUri` | - | Required. Custom schemes must be reverse-DNS, lowercase (`gg.ai.chat:/oauth/callback`). |
| `redirectScheme` | derived from `redirectUri` | What the browser comes back to. |
| `scopes` | `openid profile email offline_access` | Space-free tokens. |
| `locale` | `en` | `Accept-Language` for server-side messages. |
| `automaticallyApproveConsent` | `true` | See "Consent" below. |
| `endpoints` | the GGID paths | Override individual paths. |

Every request carries `X-Tenant-ID`, `Accept-Language`, `User-Agent: ggid-react-native-sdk/0.1.0`
and `Accept: application/json`; authenticated calls add `Authorization: Bearer <access token>`.

## Use

```ts
// 1. Sign in - hosted page in the browser session. `null` when the person dismissed it.
const session = await ggid.hostedSignIn();

// or a connector the tenant enabled
const connectors = await ggid.socialConnectors();
await ggid.signInWithConnector(connectors[0]);

// or Sign in with Apple (native sheet, browser flow as fallback)
await ggid.signInWithApple();

// 2. Hand the ID token to your backend (it is a ggid RS256 JWT, lifetime 1 h)
const idToken = await ggid.getIdToken();   // refreshes when inside the 60 s window

// 3. Profile
const profile = await ggid.userProfile();  // { sub, username, name, email, emailVerified, roles, permissions, picture }

// 4. Later
await ggid.restore();                      // the stored session, without network
await ggid.validSession();                 // refreshes if needed
await ggid.signOut();                      // revokes refresh + access token, clears the store, never throws
```

React:

```tsx
const auth = useGGIDAuth(ggid);
// auth.session, auth.loading, auth.error, auth.isAuthenticated
// auth.signIn(), auth.signInWith(connector), auth.signInWithApple(), auth.refresh(), auth.signOut()
```

Deep-link callbacks you receive yourself (`Linking.addEventListener('url', ...)`) are
completed with `ggid.completeSignIn(url)` - it verifies `state`, exchanges the code and
checks the ID token's `nonce` against the attempt the last `signIn*` opened.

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
- **Browser session**: `react-native-inappbrowser-reborn` needs no plist entry; injected
  `react-native-app-auth` uses `ASWebAuthenticationSession` with the same scheme.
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
| Connector sign-in | `GET {issuer}/api/v1/auth/social/{provider}?redirect_uri&tenant_id&client_id&code_challenge&code_challenge_method=S256&scope&state&nonce` |
| Token exchange | `POST /oauth/token` `application/x-www-form-urlencoded`: `grant_type=authorization_code&code&redirect_uri&client_id&code_verifier` |
| Refresh | `POST /oauth/token` form: `grant_type=refresh_token&refresh_token&client_id&scope` (the granted scopes, named) |
| Sign out | `POST /oauth/revoke` form: `token&token_type_hint=refresh_token&client_id`, then the same with `token_type_hint=access_token` |
| Profile | `GET /api/v1/oauth/userinfo` (Bearer); `GET /api/v1/auth/me` for a social session the former refuses |
| Connectors | `GET /api/v1/auth/social/connectors?client_id` |
| Sign in with Apple | `POST /api/v1/auth/social/apple/native` JSON: `{code, client_id, redirect_uri, code_challenge, code_challenge_method: "S256", state, nonce, user?: {first_name, last_name}, scope}`; the `redirect` it answers is opened in the browser session and completes like hosted sign-in |
| Account deletion | `POST /api/v1/auth/account/delete` JSON (Bearer): `{confirm: "DELETE", password}` or `{confirm: "DELETE", apple_code, client_id}` |

Tokens: access token RS256 15 min, ID token 1 h, refresh token 30 days rotating (reuse
invalidates the whole family - `session_expired`). `validSession()` refreshes inside the
last 60 s of the access token's or the ID token's life; concurrent callers share one
request.

## Errors

Every failure is a `GGIDError` with a stable `code` (plus `status`, `retryAfterSeconds`,
`requestId`, `cause`):

`invalid_configuration` `invalid_client` `invalid_grant` `invalid_request` `invalid_state`
`invalid_nonce` `auth_ticket_rejected` `session_expired` `consent_required`
`account_choice_required` `social_sign_in_cancelled` `social_sign_in_failed`
`social_sign_in_unavailable` `apple_sign_in_unavailable` `network_error` `server_error`
`rate_limited` `unauthorized` `not_found` `decoding_error` `password_not_set`
`invalid_credentials` `reauthentication_required` `storage_error`

Notes:

- A code refused at the token endpoint (`invalid_grant`: expired, reused, PKCE or
  `redirect_uri` mismatch) is `auth_ticket_rejected` - sign in again.
- A refresh refused with 400 / 401 is `session_expired` and the stored session is cleared.
- 429 is `rate_limited` with `retryAfterSeconds` from `Retry-After`; 5xx is `server_error`.
- The hosted and connector flows resolve `null` when the person cancels (browser dismissed
  or the page answered `access_denied`).

## Consent and account choice

- A connector sign-in that needs consent renders the consent page in the browser session;
  the person approves and the redirect carries the code. `automaticallyApproveConsent`
  is kept for parity with the Swift SDK and is a no-op in 0.1.0 (React Native `fetch`
  cannot observe a 302 to a custom scheme, so the SDK never follows `consent_url`
  server-side). `approveConsent(consent, attempt)` exists for transports that do.
- Sign in with Apple for an Apple Account that belongs to no account yet: by default
  the account is created without asking (`POST /api/v1/auth/social/provision`
  `{state, action: "create"}`), then the redirect is followed and the session stored.
  With `automaticallyApproveConsent: false` the sign-in throws `account_choice_required`;
  `error.cause` carries `{ state, email?, name?, expiresIn, attempt }`, and the app settles it
  with `client.resolveAccountChoice(choice, { action: 'create' })` or
  `{ action: 'bind', username, password, mfaCode? }` (bind → `reauthentication_required` when
  the account needs MFA, `social_sign_in_failed`/`already_linked`, `password_not_set`).

## Not in 0.1.0

- Password / ticket flow (`POST /auth/verify` + `auth_ticket`), backup codes
- MFA (TOTP, WebAuthn, LDAP), password reset, `mfa_required` on account choice
- Sign-up (`POST /auth/register`)
- PAR / JAR, the device grant
- Bind with MFA (`mfa_required` on account choice) beyond the error it surfaces

## Development

```bash
npm run typecheck   # tsc --noEmit
npm test            # jest + ts-jest
npm run build       # dist/ with .d.ts
```

The client is built from ports (`GGIDTransport`, `GGIDSessionStore`, `GGIDWebAuthSession`,
`GGIDAppleAuthSession`, `GGIDCrypto`); pass fakes through the second constructor argument
in tests - see `__tests__/helpers.ts`.

## License

Apache 2.0
