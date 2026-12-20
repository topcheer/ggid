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

/** Endpoint paths relative to the issuer (`GGIDConfig.Endpoints.standard(for:)`). */
export interface GGIDEndpoints {
  authorize: string;
  token: string;
  revoke: string;
  userInfo: string;
  authMe: string;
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
  /** Follow a `consent_url` automatically instead of throwing `consent_required`. Default `true`. */
  automaticallyApproveConsent?: boolean;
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

/** Consent the account has not given yet (`ConsentRequest`). */
export interface GGIDConsentRequest {
  consentUrl: string;
  clientId?: string;
  clientName?: string;
  requestedScopes: string[];
  state: string;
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

export interface GGIDHttpRequest {
  method: string;
  url: string;
  headers?: Record<string, string>;
  /** A JSON object (serialized by the transport) or a pre-encoded string. */
  body?: string | Record<string, unknown>;
  /** `application/x-www-form-urlencoded` fields; encoded by the transport when `body` is absent. */
  form?: Record<string, string>;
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
 * Opens a URL in a browser-like UI and resolves with the first URL that uses
 * `redirectScheme` (`GGIDWebAuthenticationSession`). `null` means the person
 * dismissed the browser.
 */
export interface GGIDWebAuthSession {
  open(url: string, redirectScheme: string): Promise<string | null>;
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
