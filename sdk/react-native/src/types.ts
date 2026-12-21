import type { SignInAttempt } from './pkce';

/**
 * Public types of `@ggid/react-native`.
 *
 * Mirrors the Swift SDK (`sdk/swift/Sources/GGIDClient`): the config surface of
 * `GGIDConfig.swift`, the session of `Session.swift`, and the ports an app can
 * substitute in tests or on unusual platforms.
 */

export const SDK_VERSION = '0.1.0';
export const USER_AGENT = `ggid-react-native-sdk/${SDK_VERSION}`;

/** Issuer of the production deployment (`GGIDConfig.productionIssuer`). */
export const DEFAULT_ISSUER = 'https://auth.ggid.dev';
/** The default tenant every request's `X-Tenant-ID` carries. */
export const DEFAULT_TENANT_ID = '332f0d75-66df-48c5-8bb7-a50dc04e3962';
/** `GGIDConfig.defaultScopes`: profile plus a refresh token. */
export const DEFAULT_SCOPES: readonly string[] = ['openid', 'profile', 'email', 'offline_access'];

/** Seconds before expiry at which `validSession()` refreshes preemptively (`Session.refreshSkew`). */
export const REFRESH_SKEW_SECONDS = 60;

/** Default of `GGIDConfig.fetchTimeoutMs`: every request gives up after 20 s. */
export const DEFAULT_FETCH_TIMEOUT_MS = 20_000;

/** Default of `GGIDConfig.refreshTimeoutMs`: the token refresh has no timeout. */
export const DEFAULT_REFRESH_TIMEOUT_MS = 0;

/**
 * How long `signOut()` waits for a refresh that is in flight when `fetchTimeoutMs` is `0` (requests
 * have no timeout): a refresh that hangs is left behind rather than holding the sign-out for good.
 */
export const SIGN_OUT_WAIT_CEILING_MS = 60_000;

/** What a first Sign in with Apple does when the Apple Account belongs to no account yet (`GGIDConfig.accountChoice`). */
export type GGIDAccountChoiceMode = 'prompt' | 'create';
/** How the SDK follows an authorize redirect: the browser session, or the authorize endpoint asked as an API client. */
export type GGIDAuthorizeRedirect = 'browser' | 'api';

/** Endpoint paths relative to the issuer (`GGIDConfig.Endpoints.standard(for:)`). */
export interface GGIDEndpoints {
  authorize: string;
  token: string;
  revoke: string;
  userInfo: string;
  authMe: string;
  /** `POST /api/v1/auth/verify`: the credential check behind `signInWithPassword`. */
  authVerify: string;
  connectors: string;
  socialStart: string;
  socialAppleNative: string;
  socialProvision: string;
  accountDelete: string;
}

export const DEFAULT_ENDPOINTS: GGIDEndpoints = {
  authorize: '/oauth/authorize',
  token: '/oauth/token',
  revoke: '/oauth/revoke',
  userInfo: '/api/v1/oauth/userinfo',
  authMe: '/api/v1/auth/me',
  authVerify: '/api/v1/auth/verify',
  connectors: '/api/v1/auth/social/connectors',
  socialStart: '/api/v1/auth/social',
  socialAppleNative: '/api/v1/auth/social/apple/native',
  socialProvision: '/api/v1/auth/social/provision',
  accountDelete: '/api/v1/auth/account/delete',
};

/**
 * What the app passes to `new GGIDClient(config)`. Every optional field has the
 * default the Swift SDK uses; `clientId` and `redirectUri` have none.
 */
export interface GGIDConfig {
  /** Issuer of the GGID deployment. Default `https://auth.ggid.dev`. */
  issuer?: string;
  /** The app's OAuth client id (a public client with PKCE). */
  clientId: string;
  /** Tenant id sent as `X-Tenant-ID`. Defaults to the production tenant. */
  tenantId?: string;
  /** Registered redirect URI, e.g. `gg.ai.chat:/oauth/callback` (exact match server-side). */
  redirectUri: string;
  /** Scheme the browser comes back to. Derived from `redirectUri` when omitted. */
  redirectScheme?: string;
  /** Space-free scope tokens. Default `openid profile email offline_access`. */
  scopes?: string[];
  /** `Accept-Language` for server-side messages. Default `en`. */
  locale?: string;
  /** Follow a `consent_url` automatically instead of throwing `consent_required`. Default `true`. Consent only - see `accountChoice`. */
  automaticallyApproveConsent?: boolean;
  /**
   * How the authorize redirect that follows the Sign in with Apple sheet, the password sign-in's
   * ticket (and a consent approval) is
   * followed. `'browser'` (default): the browser session opens it - a consent page renders where one is
   * needed, and the browser shows on every sign-in. `'api'`: the SDK asks the authorize endpoint
   * with `response_mode=json` and reads its JSON answer - no browser at all. The service then has to
   * know the mode (`{"status":"authorized","redirect":...}`), which React Native needs because its
   * `fetch` cannot read a 3xx `Location`.
   */
  authorizeRedirect?: GGIDAuthorizeRedirect;
  /**
   * A first Sign in with Apple whose Apple Account belongs to no account yet.
   * `'prompt'` (default): the call throws `GGIDError('account_choice_required')`
   * carrying `accountChoice`, and the app settles it with `resolveAccountChoice()`
   * (create the account, or bind it to an existing one). `'create'`: the account
   * is created without asking. Consent has its own switch above.
   */
  accountChoice?: GGIDAccountChoiceMode;
  /** Timeout of every request in milliseconds. Default `20000`; `0` disables it. */
  fetchTimeoutMs?: number;
  /**
   * Timeout of the token refresh alone (`POST /oauth/token`, `grant_type=refresh_token`).
   * Default `0` - none. A refresh that gives up is not safely retryable: the
   * server may have rotated the token already, and a second use of the old one
   * is a replay that revokes the whole family. `fetchTimeoutMs` keeps covering
   * every other request.
   */
  refreshTimeoutMs?: number;
  /** Override individual endpoint paths. */
  endpoints?: Partial<GGIDEndpoints>;
}

/** `GGIDConfig` with every default applied (`resolveConfig`). */
export interface ResolvedGGIDConfig {
  issuer: string;
  clientId: string;
  tenantId: string;
  redirectUri: string;
  redirectScheme: string;
  scopes: string[];
  locale: string;
  automaticallyApproveConsent: boolean;
  authorizeRedirect: GGIDAuthorizeRedirect;
  accountChoice: GGIDAccountChoiceMode;
  fetchTimeoutMs: number;
  refreshTimeoutMs: number;
  endpoints: GGIDEndpoints;
}

/** An authenticated end-user session (`Session.swift`), persisted by a `GGIDSessionStore`. */
export interface GGIDSession {
  accessToken: string;
  /** Present when the session was created with the `offline_access` scope. */
  refreshToken?: string;
  /** Present whenever the server issued one (the authorization-code flow always does). */
  idToken?: string;
  /** Epoch milliseconds at which the access token expires. */
  expiresAt: number;
  /** Epoch milliseconds of the ID token's own `exp`, when it has a readable one. */
  idTokenExpiresAt?: number;
  /** The granted scopes, space separated. */
  scope?: string;
  clientId: string;
  tenantId: string;
  /** Provider slug (`apple`, `google`, ...) when a social connector signed the person in. */
  signInProvider?: string;
  /** `sub` of the ID token, when there is one. */
  sub?: string;
}

/** Profile of the signed-in user (`UserProfile`, extended with roles / permissions / picture). */
export interface GGIDUserProfile {
  sub: string;
  username?: string;
  name?: string;
  email?: string;
  emailVerified?: boolean;
  roles?: string[];
  permissions?: string[];
  picture?: string;
}

/** A sign-in connector the tenant enabled (`GGIDSocialConnector`). */
export interface GGIDSocialConnector {
  id: string;
  name: string;
  /** Provider slug (`apple`, `google`, `okta`, ...). */
  provider: string;
  icon?: string;
  /** Whether this app's client may sign in with the connector from the system's own sheet. */
  native?: boolean;
}

/** Pending account choice of a first Sign in with Apple (`GGIDAccountChoice`). */
export interface GGIDAccountChoice {
  email?: string;
  name?: string;
  /** Seconds the service keeps the choice open. */
  expiresIn: number;
  state: string;
  /** The sign-in attempt the choice belongs to; needed to finish after a `create`/`bind`. */
  attempt?: SignInAttempt;
}

/**
 * How to settle a pending account choice (`GGIDAccountChoiceAction`): create a
 * fresh account for the Apple Account, or bind it to an existing one by
 * username + password (and an MFA code where that account requires one - sent
 * as `mfa_code`, the field the server reads; `mfaCode` is accepted as a synonym).
 */
export type GGIDAccountChoiceAction =
  | { action: 'create' }
  | { action: 'bind'; username: string; password: string; mfaCode?: string; mfa_code?: string };

/** Consent the account has not given yet (`ConsentRequest`). */
export interface GGIDConsentRequest {
  consentUrl: string;
  clientId?: string;
  clientName?: string;
  requestedScopes: string[];
  state: string;
  /** The sign-in attempt the consent belongs to (holds the PKCE verifier `approveConsent` exchanges the code with). */
  attempt?: SignInAttempt;
}

/** What `signInWithPassword` signs in with: the account's username or its e-mail address, and its password. */
export interface GGIDPasswordCredentials {
  /** The username or the e-mail address - the server accepts either spelling. */
  username: string;
  password: string;
}

/**
 * The second factor a password sign-in needs (`MFAChallenge`): what a `mfa_required` error
 * carries and what `verifyMFA(challenge, code)` continues. The password is not on it - the
 * client keeps the pending one in memory for `verifyMFA` alone.
 */
export interface GGIDMFAChallenge {
  /** The username (or e-mail address) the sign-in was started with. */
  username: string;
  /** `true` when the server reported the account has no second factor enrolled yet and asks it to be enrolled now. */
  enrollmentRequired: boolean;
  /** Method names the server reported (e.g. `['totp']`); `['totp']` where it named none, as the Swift SDK reads it. */
  methods: string[];
  /** The sign-in attempt the challenge belongs to. */
  attempt?: SignInAttempt;
}

/** Outcome of `signOut()`: what the server confirmed (`SignOutReport`). */
export interface GGIDSignOutReport {
  accessTokenRevoked: boolean;
  refreshTokenRevoked: boolean;
}

/** What the platform's "Sign in with Apple" sheet returned for one request. */
export interface GGIDAppleCredential {
  identityToken: string;
  /** The one-time code the service exchanges for the Apple identity. */
  authorizationCode?: string;
  user: string;
  fullName?: { givenName?: string | null; familyName?: string | null };
  email?: string;
}

// ---------------------------------------------------------------------------
// Ports
// ---------------------------------------------------------------------------

/** The subset of `AbortSignal` the SDK uses (the DOM lib is not referenced here). */
export interface GGIDAbortSignal {
  readonly aborted: boolean;
  addEventListener(type: 'abort', listener: () => void): void;
  removeEventListener(type: 'abort', listener: () => void): void;
}

export interface GGIDHttpRequest {
  method: string;
  url: string;
  headers?: Record<string, string>;
  /** A JSON object (serialized by the transport) or a pre-encoded string. */
  body?: string | Record<string, unknown>;
  /** `application/x-www-form-urlencoded` fields; encoded by the transport when `body` is absent. */
  form?: Record<string, string>;
  /** Aborted when the request outlives `fetchTimeoutMs`; a transport that can should abort the underlying call. */
  signal?: GGIDAbortSignal;
}

export interface GGIDHttpResponse {
  status: number;
  headers: Record<string, string>;
  body: string;
}

/** A single HTTP request, independent of the networking stack (`HTTPTransport`). */
export interface GGIDTransport {
  request(req: GGIDHttpRequest): Promise<GGIDHttpResponse>;
}

/** Persists the session (`SessionStoring`). Methods may be sync or async. */
export interface GGIDSessionStore {
  load(): GGIDSession | null | Promise<GGIDSession | null>;
  save(session: GGIDSession): void | Promise<void>;
  clear(): void | Promise<void>;
}

/**
 * Opens a URL in a browser-like UI and resolves with the callback URL the
 * browser came back with (`GGIDWebAuthenticationSession`). `null` means the
 * person dismissed the browser.
 *
 * `redirectUri` is the app's registered redirect URI (`config.redirectUri`) -
 * the full spelling, `gg.ai.chat:/oauth/callback`: Android's in-app browser
 * matches the callback by prefix, iOS reads its scheme. The callback may carry
 * any slash spelling (`scheme:/path`, `scheme://path`, `scheme:///path`); the
 * client normalises it before parsing.
 */
export interface GGIDWebAuthSession {
  open(url: string, redirectUri: string): Promise<string | null>;
}

/** The platform's "Sign in with Apple" sheet (`GGIDNativeAuthorizationSession`). `null` = dismissed. */
export interface GGIDAppleAuthSession {
  requestCredential(): Promise<GGIDAppleCredential | null>;
}

/** Random bytes, SHA-256 and base64url (`PKCE.swift`). */
export interface GGIDCrypto {
  randomBytes(count: number): Uint8Array;
  sha256(input: Uint8Array): Uint8Array;
  base64url(bytes: Uint8Array): string;
  base64urlToString(value: string): string;
}

/** Dependencies `GGIDClient` may be given; every one has a default. */
export interface GGIDClientDeps {
  transport?: GGIDTransport;
  store?: GGIDSessionStore;
  webAuth?: GGIDWebAuthSession;
  appleAuth?: GGIDAppleAuthSession;
  crypto?: GGIDCrypto;
  /** Clock, epoch milliseconds. Tests freeze it. */
  now?: () => number;
}

/** Raw token-endpoint response (`TokenResponse`); `expires_in` is read as a number or numeric string. */
export interface GGIDTokenResponse {
  access_token: string;
  token_type?: string;
  expires_in?: number | string;
  refresh_token?: string;
  id_token?: string;
  scope?: string;
}
