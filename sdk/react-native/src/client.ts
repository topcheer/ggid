/**
 * `GGIDClient` - the React Native port of the Swift SDK's `GGIDClient`:
 * hosted / social / Apple sign-in over the authorization-code flow with PKCE,
 * a Keychain-backed session with single-flight rotating refresh, userinfo,
 * sign-out with revocation and account deletion.
 *
 * Request shapes mirror, one to one:
 *   - `AuthorizationCodeFlow.swift`  (authorize URL, token exchange, nonce check, carry-over;
 *     verify -> auth_ticket -> authorize: `signInWithPassword`)
 *   - `SocialSignIn.swift`           (social start URL, callback parsing, connectors)
 *   - `AppleNativeSignIn.swift`      (POST /api/v1/auth/social/apple/native, account choice, consent)
 *   - `SessionManagement.swift`      (60 s skew, single-flight refresh, sign-out order, revoke)
 *   - `AccountDeletion.swift`        (POST /api/v1/auth/account/delete)
 *   - `APIClient.swift` / `GGIDError.swift` (headers, form coding, error collapse)
 *
 * Refreshes and sign-outs are single-flight per instance (`SingleFlight`) and, beyond
 * that, shared between instances for the same refresh token / client key
 * (`refreshesInFlight`, `signOutsInFlight`) - two `GGIDClient`s over one session
 * must never rotate one refresh token twice. One instance per app is still the
 * recommendation.
 */

import { SingleFlight } from './singleFlight';
import { createAttempt, SignInAttempt } from './pkce';
import * as adapters from './adapters';
import { encodeForm, parseFragment, parseQuery } from './form';
import { decodeIdTokenClaims, decodeJwt } from './jwt';
import { isCallbackFor, nonEmpty, normaliseCallback, resolveConfig } from './config';
import { createDefaultCrypto } from './crypto';
import { afterMilliseconds, createAbortController } from './timers';
import { GGIDError, asNetworkError, isGGIDError } from './errors';
import {
  GGIDAccountChoice,
  GGIDAccountChoiceAction,
  GGIDAppleCredential,
  GGIDClientDeps,
  GGIDConfig,
  GGIDConsentRequest,
  GGIDHttpRequest,
  GGIDHttpResponse,
  GGIDMFAChallenge,
  GGIDPasswordCredentials,
  GGIDSocialConnector,
  GGIDSignOutReport,
  GGIDTokenResponse,
  GGIDSession,
  GGIDUserProfile,
  GGIDWebAuthSession,
  REFRESH_SKEW_SECONDS,
  ResolvedGGIDConfig,
  SIGN_OUT_WAIT_CEILING_MS,
  USER_AGENT,
} from './types';

export type { GGIDAccountChoice, GGIDAccountChoiceAction } from './types';

// ---------------------------------------------------------------------------
// Flights shared by every GGIDClient of this process
// ---------------------------------------------------------------------------

/**
 * Refreshes in flight, keyed by issuer, client id and the refresh token being
 * rotated. The server treats a second use of the same refresh token as a replay
 * and revokes the whole token family, so two instances (`useMemo(() => new
 * GGIDClient(...))` in two components, a background job) must never rotate one
 * token at the same time: they await the same request, then read the stored
 * session. One instance per app is still the recommendation; this is the net.
 */
const refreshesInFlight = new Map<string, Promise<GGIDSession>>();

/** Sign-outs in flight, keyed by issuer, client id and tenant, so concurrent `signOut()` calls revoke each token once. */
const signOutsInFlight = new Map<string, Promise<GGIDSignOutReport>>();

/**
 * Sign-out epochs, keyed by issuer, client id and tenant: bumped the moment a
 * sign-out (or an account deletion) revokes. A refresh that began before the
 * bump never stores what the server answered - the person left - and revokes
 * the freshly issued tokens instead, so a refresh finishing late cannot bring
 * a signed-out session back (`signOut` lets a refresh in flight finish first;
 * this is the net for a refresh that starts or outlives it).
 */
const signOutEpochs = new Map<string, number>();

/** Refresh calls in flight per issuer, client id and tenant: a sign-out lets them finish before it revokes, so it revokes the tokens that are current. */
const refreshesPerClient = new Map<string, Set<Promise<GGIDSession>>>();

/** Client keys whose sign-out (or account deletion) is under way: a refresh that starts meanwhile is refused outright. */
const signOutsInProgress = new Set<string>();

function signOutEpoch(key: string): number {
  return signOutEpochs.get(key) ?? 0;
}

function trackRefresh(key: string, flight: Promise<GGIDSession>): void {
  const flights = refreshesPerClient.get(key) ?? new Set<Promise<GGIDSession>>();
  flights.add(flight);
  refreshesPerClient.set(key, flights);
  const forget = (): void => {
    flights.delete(flight);
    if (flights.size === 0 && refreshesPerClient.get(key) === flights) refreshesPerClient.delete(key);
  };
  flight.then(forget, forget);
}

/** Forgets a finished flight - only if the map still holds that very promise. */
function forgetWhenSettled<T>(flights: Map<string, Promise<T>>, key: string, flight: Promise<T>): void {
  const forget = (): void => {
    if (flights.get(key) === flight) flights.delete(key);
  };
  flight.then(forget, forget);
}

// ---------------------------------------------------------------------------
// Response helpers (APIClient.swift / JSON.swift / HTTPTransport.swift)
// ---------------------------------------------------------------------------

export function headerOf(headers: Record<string, string> | undefined, name: string): string | undefined {
  if (!headers) return undefined;
  const lower = name.toLowerCase();
  for (const key of Object.keys(headers)) {
    if (key.toLowerCase() === lower) return headers[key];
  }
  return undefined;
}

/** `Retry-After` as seconds: a delta-seconds value as is; an HTTP-date is not parsed here (RN has no Date.parse for IMF-fixdate guarantees). */
export function retryAfterSeconds(headers: Record<string, string> | undefined): number | undefined {
  const raw = nonEmpty(headerOf(headers, 'Retry-After'));
  if (!raw) return undefined;
  const seconds = Number(raw);
  if (Number.isFinite(seconds) && seconds >= 0) return seconds;
  const date = Date.parse(raw);
  if (!Number.isNaN(date)) return Math.max(0, (date - Date.now()) / 1000);
  return undefined;
}

export function parseJsonObject(body: string): Record<string, unknown> | null {
  if (typeof body !== 'string' || body.length === 0) return null;
  try {
    const value: unknown = JSON.parse(body);
    return typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

export function isJsonResponse(response: GGIDHttpResponse): boolean {
  const contentType = headerOf(response.headers, 'Content-Type')?.toLowerCase() ?? '';
  if (contentType.length > 0) return contentType.includes('json');
  // No content type: a body that parses as a JSON object is JSON (tests, minimal transports).
  return parseJsonObject(response.body) !== null;
}

/** `APIErrorInfo`: `error` (string or envelope), `error_description`, `request_id`, `error_code`. */
export interface APIErrorInfo {
  code?: string;
  message?: string;
  description?: string;
  requestId?: string;
  errorCode?: string;
  /** Message and description joined, for `invalid_request`. */
  text: string;
}

export function errorInfo(body: string): APIErrorInfo {
  const json = parseJsonObject(body) ?? {};
  const info: APIErrorInfo = { text: '' };
  info.errorCode = typeof json.error_code === 'string' ? json.error_code : undefined;
  if (typeof json.error === 'string') {
    info.code = json.error;
  } else if (json.error && typeof json.error === 'object') {
    const envelope = json.error as Record<string, unknown>;
    info.code = typeof envelope.code === 'string' ? envelope.code : undefined;
    info.message = typeof envelope.message === 'string' ? envelope.message : undefined;
    if (typeof envelope.request_id === 'string') info.requestId = envelope.request_id;
  }
  if (typeof json.error_description === 'string') info.description = json.error_description;
  if (!info.requestId && typeof json.request_id === 'string') info.requestId = json.request_id;
  info.text = [info.message, info.description].filter((part): part is string => !!part).join('. ');
  return info;
}

/** `GGIDError.common`: status-code driven mapping shared by every endpoint. */
export function commonError(response: GGIDHttpResponse): GGIDError | undefined {
  if (response.status === 429) {
    return new GGIDError('rate_limited', 'The server rate-limited the request.', {
      status: 429,
      retryAfterSeconds: retryAfterSeconds(response.headers),
      requestId: errorInfo(response.body).requestId,
    });
  }
  if (response.status >= 500) {
    return new GGIDError('server_error', `The server answered HTTP ${response.status}.`, {
      status: response.status,
      requestId: errorInfo(response.body).requestId,
    });
  }
  return undefined;
}

// ---------------------------------------------------------------------------
// Authorize-endpoint outcome (AuthorizationCodeFlow.parseAuthorize)
// ---------------------------------------------------------------------------

export type AuthorizeOutcome =
  | { kind: 'code'; code: string; state: string | undefined }
  | { kind: 'consent'; consent: GGIDConsentRequest }
  | { kind: 'ticket_rejected' };

/**
 * Read the authorize endpoint's answer (`AuthorizationCodeFlow.parseAuthorize`):
 * a 3xx `Location` with the code or an error, a 200 JSON `consent_required`,
 * a 200 without JSON (the hosted login page: the ticket was not honoured), or
 * an error collapsed to a `GGIDError`.
 */
export function parseAuthorizeResponse(
  response: GGIDHttpResponse,
  context: { fallbackState: string; issuer: string; defaultScopes: readonly string[]; attempt?: SignInAttempt; redirectUri?: string },
): AuthorizeOutcome {
  // The answer's target must be the registered redirect URI - as the browser session checks the
  // callback it is handed (`isCallbackFor`); the API path reads the target out of the answer itself.
  const target = (url: string): string => {
    if (url && context.redirectUri && !isCallbackFor(url, context.redirectUri)) {
      throw new GGIDError('invalid_request', 'The authorize answer redirects elsewhere than the registered redirectUri.', { status: response.status });
    }
    return url;
  };
  if (response.status >= 300 && response.status <= 399) {
    // The redirect carries the registered redirect URI; iOS may hand it back in any slash spelling.
    const query = parseQuery(normaliseCallback(target(headerOf(response.headers, 'Location') ?? '')));
    if (nonEmpty(query.code)) return { kind: 'code', code: query.code as string, state: query.state };
    if (query.error !== undefined) {
      throw new GGIDError('invalid_request', [query.error, query.error_description].filter(Boolean).join(': '), { status: response.status });
    }
    throw new GGIDError('decoding_error', 'The authorize endpoint redirected without a code.', { status: response.status });
  }
  const json = parseJsonObject(response.body);
  const info = errorInfo(response.body);
  if (response.status === 200) {
    if (!isJsonResponse(response) || !json) return { kind: 'ticket_rejected' };
    if (json.status === 'consent_required') {
      const relative = typeof json.consent_url === 'string' ? json.consent_url : undefined;
      if (!relative) throw new GGIDError('decoding_error', 'consent_required without consent_url.');
      const requestedScopes = Array.isArray(json.requested_scopes)
        ? json.requested_scopes.filter((s): s is string => typeof s === 'string')
        : [...context.defaultScopes];
      const state = typeof json.state === 'string' && json.state.length > 0 ? json.state : context.fallbackState;
      return {
        kind: 'consent',
        consent: {
          consentUrl: absoluteUrl(relative, context.issuer),
          clientId: typeof json.client_id === 'string' ? json.client_id : undefined,
          clientName: typeof json.client_name === 'string' ? json.client_name : undefined,
          requestedScopes,
          state,
          attempt: context.attempt,
        },
      };
    }
    if (json.status === 'authorized') {
      // The service followed its own redirect for an API client (React Native cannot read a 3xx Location):
      // the client's callback URL with the code, as JSON.
      const redirect = typeof json.redirect === 'string' ? json.redirect : undefined;
      const query = redirect ? parseQuery(normaliseCallback(target(redirect))) : {};
      if (!nonEmpty(query.code)) throw new GGIDError('decoding_error', 'authorized without a redirect carrying the code.', { status: 200 });
      return { kind: 'code', code: query.code as string, state: query.state };
    }
    throw new GGIDError('invalid_request', info.text || 'HTTP 200', { status: 200, requestId: info.requestId });
  }
  const common = commonError(response);
  if (common) throw common;
  switch (info.code) {
    case 'invalid_client':
    case 'unauthorized_client':
      throw new GGIDError('invalid_client', info.text || 'invalid_client', { status: response.status, requestId: info.requestId });
    case 'invalid_request':
      if (/redirect[ _]uri/i.test(info.text)) {
        throw new GGIDError('invalid_configuration', info.text, { status: response.status, requestId: info.requestId });
      }
      break;
    default:
      break;
  }
  throw new GGIDError('invalid_request', info.text || `HTTP ${response.status}`, { status: response.status, requestId: info.requestId });
}

/** Resolve a relative `redirect` / `consent_url` against the issuer. */
export function absoluteUrl(value: string, issuer: string): string {
  if (/^[A-Za-z][A-Za-z0-9+.\-]*:\/\//.test(value)) return value;
  if (value.startsWith('/')) return `${issuer}${value}`;
  return `${issuer}/${value}`;
}

/**
 * `response_mode=json` on an authorize URL: the service then answers a success as
 * `{"status":"authorized","redirect":...}` instead of a 302 - for a runtime that cannot read
 * a 3xx `Location` (React Native). Already present on a `consent_url` the service hands out.
 */
export function withResponseModeJson(url: string): string {
  if (/[?&]response_mode=/.test(url)) return url;
  return `${url}${url.includes("?") ? "&" : "?"}response_mode=json`;
}

// ---------------------------------------------------------------------------
// Verify-endpoint outcome (AuthorizationCodeFlow.parseVerify)
// ---------------------------------------------------------------------------

/** What `POST /api/v1/auth/verify` decided: a ticket to authorize with, or a sign-in that is not finished yet. */
export type VerifyOutcome =
  | { kind: 'ticket'; ticket: string }
  | {
      kind: 'mfa_required';
      /** The service's sentence (`MFA required`, `invalid MFA code`). */
      message: string;
      status: number;
      requestId?: string;
      /** `true` when the service asks for a second factor to be enrolled now. */
      enrollmentRequired: boolean;
      /** The methods the service named; `['totp']` where it named none, as the Swift SDK reads it. */
      methods: string[];
    }
  | { kind: 'password_change_required'; userId: string };

/**
 * Read the verify endpoint's answer (`AuthorizationCodeFlow.parseVerify`). Outcomes: HTTP 200
 * with `auth_ticket`, 200 with `must_change_password`, and a 403 that says MFA is needed (the
 * password was right). Everything else is thrown as a `GGIDError`, named by the service's
 * stable code where it has one and by the status otherwise: `invalid_credentials` (401, with
 * `remainingAttempts`), `account_locked` (423, with `retryAfterSeconds`), `email_not_verified`
 * (403 `email_verification_required`), `rate_limited` / `server_error` (`commonError`),
 * `invalid_request` for the rest. A code that was refused (401 after `mfa_code` was sent) is
 * `mfa_required` again, so the app asks for the code once more (`verifyMFA`).
 */
export function parseVerifyResponse(response: GGIDHttpResponse, context: { mfaCodeSupplied: boolean }): VerifyOutcome {
  const json = parseJsonObject(response.body);
  const info = errorInfo(response.body);
  const requestId = info.requestId ?? (typeof json?.request_id === 'string' ? json.request_id : undefined);
  // The stable code: `error_code` where the service writes it, or a top-level `code` beside a sentence-shaped `error`.
  const stableCode = info.errorCode ?? (typeof json?.code === 'string' ? json.code : undefined);
  const sentence = typeof json?.error === 'string' && json.error ? json.error : '';
  const text = info.text || sentence || `HTTP ${response.status}`;
  const mentionsMfa = json?.mfa_required === true || stableCode === 'mfa_required' || /mfa/i.test(text);
  const details = { status: response.status, requestId, retryAfterSeconds: retryAfterSeconds(response.headers) };
  const mfaRequired = (): VerifyOutcome => {
    const named = json?.methods;
    const methods = Array.isArray(named) ? named.filter((method): method is string => typeof method === 'string') : [];
    return {
      kind: 'mfa_required',
      message: text,
      status: response.status,
      requestId,
      enrollmentRequired: json?.enrollment_required === true,
      methods: methods.length > 0 ? methods : ['totp'],
    };
  };

  if (response.status === 200) {
    if (json?.must_change_password === true) {
      return { kind: 'password_change_required', userId: typeof json.user_id === 'string' ? json.user_id : '' };
    }
    const ticket = nonEmpty(typeof json?.auth_ticket === 'string' ? json.auth_ticket : undefined);
    if (ticket) return { kind: 'ticket', ticket };
    // 200 without a ticket: the service could not mint one. The sign-in cannot continue.
    throw new GGIDError('server_error', 'The verify endpoint answered HTTP 200 without an auth ticket.', { status: 200, requestId });
  }
  if (stableCode === 'email_not_verified' || stableCode === 'email_verification_required') {
    throw new GGIDError('email_not_verified', text, details);
  }
  switch (response.status) {
    case 401:
      // A code was sent and refused, or the service says so: the password was right, ask again.
      if (context.mfaCodeSupplied || mentionsMfa) return mfaRequired();
      throw new GGIDError('invalid_credentials', text, { ...details, remainingAttempts: finiteNumber(json?.remaining_attempts) });
    case 403:
      if (mentionsMfa) return mfaRequired();
      break;
    case 423:
      throw new GGIDError('account_locked', text, { ...details, retryAfterSeconds: details.retryAfterSeconds ?? finiteNumber(json?.retry_after) });
    default:
      break;
  }
  const common = commonError(response);
  if (common) throw common;
  throw new GGIDError('invalid_request', text, details);
}

// ---------------------------------------------------------------------------
// Sign-in outcomes that are not a session
// ---------------------------------------------------------------------------

const APPLE_NATIVE_UNAVAILABLE = Symbol('appleNativeUnavailable');
class AppleNativeUnavailable extends Error {
  readonly kind = APPLE_NATIVE_UNAVAILABLE;
}

/**
 * The credentials of a password sign-in that answered `mfa_required`, kept in memory -
 * on this instance only - for `verifyMFA(challenge, code)`: never stored, never on an error.
 */
interface PendingPasswordSignIn {
  username: string;
  password: string;
  attempt: SignInAttempt;
}

// ---------------------------------------------------------------------------
// Client
// ---------------------------------------------------------------------------

export class GGIDClient {
  readonly config: ResolvedGGIDConfig;
  private readonly transport: NonNullable<GGIDClientDeps['transport']>;
  private readonly store: NonNullable<GGIDClientDeps['store']>;
  private readonly webAuth: GGIDWebAuthSession;
  private readonly appleAuth: GGIDClientDeps['appleAuth'];
  private readonly crypto: NonNullable<GGIDClientDeps['crypto']>;
  private readonly now: () => number;
  private readonly flight = new SingleFlight();
  /** The attempt the last `signIn*` opened; `completeSignIn(url)` without an attempt uses it. */
  private pendingAttempt: SignInAttempt | null = null;
  /** The password of a `signInWithPassword` that answered `mfa_required`, for `verifyMFA` alone (`PendingPasswordSignIn`). */
  private pendingPassword: PendingPasswordSignIn | null = null;

  constructor(config: GGIDConfig, deps: GGIDClientDeps = {}) {
    this.config = resolveConfig(config);
    this.transport = deps.transport ?? adapters.createFetchTransport();
    this.store = deps.store ?? adapters.createDefaultStore(this.config);
    this.webAuth = deps.webAuth ?? adapters.createWebAuthSession({ redirectUri: this.config.redirectUri });
    this.appleAuth = deps.appleAuth ?? adapters.createAppleAuthSession();
    this.crypto = deps.crypto ?? createDefaultCrypto();
    this.now = deps.now ?? Date.now;
  }

  // -------------------------------------------------------------------------
  // Session
  // -------------------------------------------------------------------------

  /** The stored session when it belongs to this client and tenant. No network. */
  async currentSession(): Promise<GGIDSession | null> {
    return this.loadMatchingSession();
  }

  /** The stored session when it can still be used - as is or through a refresh. No network. */
  async restore(): Promise<GGIDSession | null> {
    const session = await this.loadMatchingSession();
    if (!session) return null;
    if (!nonEmpty(session.refreshToken) && this.isExpired(session, this.now())) return null;
    return session;
  }

  /**
   * A session with a usable access token - and a usable ID token where it has
   * one: the stored one when both are far enough from expiry, otherwise the
   * result of a refresh. Refreshes are serialized - per instance, and shared
   * between instances rotating the same refresh token - so concurrent callers
   * share one round trip (`SessionManagement.validSession`).
   */
  async validSession(): Promise<GGIDSession> {
    const session = await this.loadMatchingSession();
    if (!session) throw new GGIDError('session_expired');
    const now = this.now();
    if (!this.isExpiring(session, now) && !this.isIdTokenExpiring(session, now)) return session;
    return this.refresh(false);
  }

  /** Exchange the stored refresh token for a new access token (`refresh(force: true)`). */
  async refresh(): Promise<GGIDSession>;
  async refresh(force: boolean): Promise<GGIDSession>;
  async refresh(force: boolean = true): Promise<GGIDSession> {
    const flight = this.flight.run(() => this.refreshOnce(force));
    trackRefresh(this.clientKey(), flight);
    return flight;
  }

  /** Issuer, client id and tenant: what the shared flights and the sign-out epoch are keyed by. */
  private clientKey(): string {
    return `${this.config.issuer}|${this.config.clientId}|${this.config.tenantId}`;
  }

  /**
   * Inside this instance's flight: read the store, then rotate the refresh token
   * through the flight every instance shares for that token (`refreshesInFlight`).
   * A caller that finds a rotation in progress awaits it and reads the session
   * the rotating instance stored (`SessionManagement.validSession`).
   */
  private async refreshOnce(force: boolean): Promise<GGIDSession> {
    // A sign-out is under way: the session is over, and rotating its token now would only mint tokens to revoke.
    if (signOutsInProgress.has(this.clientKey())) throw new GGIDError('session_expired');
    const epoch = signOutEpoch(this.clientKey());
    // Re-read: a refresh that ran while this caller waited may have replaced the session already.
    const latest = await this.loadMatchingSession();
    if (!latest) throw new GGIDError('session_expired');
    const now = this.now();
    if (!force && !this.isExpiring(latest, now) && !this.isIdTokenExpiring(latest, now)) return latest;

    const refreshToken = nonEmpty(latest.refreshToken);
    if (!refreshToken) return this.sessionWithoutRefreshToken(latest, now);

    const key = `${this.config.issuer}|${this.config.clientId}|${refreshToken}`;
    const joined = refreshesInFlight.get(key);
    if (joined) {
      const rotated = await joined;
      return this.adoptRotatedSession(rotated, refreshToken, epoch);
    }
    const own = this.rotate(refreshToken, latest, epoch);
    refreshesInFlight.set(key, own);
    forgetWhenSettled(refreshesInFlight, key, own);
    return own;
  }

  /** Without `offline_access` the session cannot be extended. Nothing can mint a fresh ID token either, so a session whose ID token is dead is over even if the access token is not. */
  private async sessionWithoutRefreshToken(latest: GGIDSession, now: number): Promise<GGIDSession> {
    if (this.isExpired(latest, now) || this.isIdTokenExpired(latest, now)) {
      await this.store.clear();
      throw new GGIDError('session_expired');
    }
    return latest;
  }

  /**
   * Another instance rotated `spentToken` while this one waited for the shared
   * flight. When both read the same store (the Keychain item is per client and
   * tenant) the rotated session is already here. A separate copy of the session
   * adopts it - otherwise its next refresh would present the spent token again.
   */
  private async adoptRotatedSession(rotated: GGIDSession, spentToken: string, epoch: number): Promise<GGIDSession> {
    const stored = await this.loadMatchingSession();
    // Signed out meanwhile: the session is over, not resurrected.
    if (!stored || signOutEpoch(this.clientKey()) !== epoch) throw new GGIDError('session_expired');
    if (stored.refreshToken === rotated.refreshToken && stored.accessToken === rotated.accessToken) return stored;
    if (stored.refreshToken === spentToken) {
      await this.store.save(rotated);
      return rotated;
    }
    // Something newer than both is here: that is the truth.
    return stored;
  }

  /** `POST /oauth/token` with `grant_type=refresh_token`; the answer becomes the stored session. */
  private async rotate(refreshToken: string, latest: GGIDSession, epoch: number): Promise<GGIDSession> {
    const form: Record<string, string | undefined> = {
      grant_type: 'refresh_token',
      refresh_token: refreshToken,
      client_id: this.config.clientId,
    };
    // The scopes the session was granted, named in the request: a server that
    // reads a refresh without `scope` as "no scope" drops `openid` and issues
    // no ID token. Asked for by name the grant stays what it was.
    const scope = nonEmpty(latest.scope) ?? this.config.scopes.join(' ');
    if (scope) form.scope = scope;

    // No timeout by default (`refreshTimeoutMs`): a refresh that gives up may have
    // rotated server-side already, and presenting the old token again is a replay.
    const response = await this.postForm(this.url(this.config.endpoints.token), form, undefined, this.config.refreshTimeoutMs);
    const token = response.status === 200 ? parseTokenResponse(response.body) : null;
    if (!token) {
      const info = errorInfo(response.body);
      if (response.status === 200) {
        throw new GGIDError('decoding_error', 'The token endpoint answered HTTP 200 without a token.', { status: 200 });
      }
      if (info.code === 'invalid_client') {
        throw new GGIDError('invalid_client', info.text || 'invalid_client', { status: response.status, requestId: info.requestId });
      }
      if (response.status === 400 || response.status === 401) {
        await this.store.clear();
        throw new GGIDError('session_expired', 'The server refused the refresh token.', {
          status: response.status,
          requestId: info.requestId,
          cause: info.code ? new GGIDError('invalid_grant', info.text || info.code) : undefined,
        });
      }
      const common = commonError(response);
      if (common) throw common;
      throw new GGIDError('invalid_request', info.text || `HTTP ${response.status}`, { status: response.status, requestId: info.requestId });
    }
    const session = this.makeSession(token, latest, latest.signInProvider);
    if (signOutEpoch(this.clientKey()) !== epoch) {
      // Signed out while this request was in the air: the person left. The answer
      // is not stored, and the tokens just issued go back to the server.
      const rotatedRefresh = nonEmpty(session.refreshToken);
      await this.revoke(rotatedRefresh ?? session.accessToken, rotatedRefresh ? 'refresh_token' : 'access_token').catch(() => undefined);
      throw new GGIDError('session_expired', 'Signed out while the refresh was in flight.');
    }
    await this.store.save(session);
    return session;
  }

  /** The ID token of a valid session. */
  async getIdToken(): Promise<string> {
    const session = await this.validSession();
    const idToken = nonEmpty(session.idToken);
    if (!idToken) {
      throw new GGIDError('invalid_request', 'The session has no ID token (the openid scope was not granted).');
    }
    return idToken;
  }

  /** The access token of a valid session. */
  async getAccessToken(): Promise<string> {
    return (await this.validSession()).accessToken;
  }

  /** Forget the stored session without touching the server. A refresh in flight cannot store its answer afterwards. */
  async clearSession(): Promise<void> {
    signOutEpochs.set(this.clientKey(), signOutEpoch(this.clientKey()) + 1);
    await this.store.clear();
  }

  // -------------------------------------------------------------------------
  // Sign-in
  // -------------------------------------------------------------------------

  /**
   * Hosted sign-in: opens the issuer's login page in the browser session, waits
   * for the callback to `redirectScheme`, exchanges the code and stores the
   * session. `null` when the person dismissed the browser (or the page
   * answered `access_denied`).
   */
  async hostedSignIn(): Promise<GGIDSession | null> {
    const attempt = createAttempt(this.crypto, this.config.redirectUri);
    const url = this.authorizeUrl(attempt);
    return this.openAndComplete(url, attempt);
  }

  /**
   * Sign in with a connector ("Continue with Apple", Google, ...): the
   * connector's page in the browser session, then the code exchange. The
   * session carries a refresh token. `null` when dismissed.
   */
  async signInWithConnector(connector: GGIDSocialConnector): Promise<GGIDSession | null> {
    const provider = nonEmpty(connector.provider);
    if (!provider) throw new GGIDError('invalid_request', 'The connector has no provider.');
    const attempt = createAttempt(this.crypto, this.config.redirectUri, provider);
    const url = this.socialStartUrl(attempt, provider);
    return this.openAndComplete(url, attempt);
  }

  /**
   * Sign in with Apple from the platform's own sheet, finished like the browser
   * flow (authorization code + PKCE, so the session carries a refresh token).
   * Where the sheet cannot run or the service has no native sign-in for this
   * client, the browser flow of the same connector takes over. `null` when
   * dismissed.
   */
  async signInWithApple(): Promise<GGIDSession | null> {
    if (!this.appleAuth) throw new GGIDError('apple_sign_in_unavailable');
    const credential = await this.appleAuth.requestCredential();
    if (!credential) return null;
    const code = nonEmpty(credential.authorizationCode);
    if (!code) throw new GGIDError('apple_sign_in_unavailable', 'The Sign in with Apple sheet returned no authorization code.');
    const attempt = createAttempt(this.crypto, this.config.redirectUri, 'apple');
    this.pendingAttempt = attempt;
    try {
      return await this.appleNativeFinish(credential, code, attempt);
    } catch (error) {
      if (error instanceof AppleNativeUnavailable) return this.signInWithConnector({ id: 'apple', name: 'Apple', provider: 'apple' });
      if (isGGIDError(error) && error.code === 'apple_sign_in_unavailable') {
        return this.signInWithConnector({ id: 'apple', name: 'Apple', provider: 'apple' });
      }
      // A first Sign in with Apple: the Apple Account belongs to no account yet.
      // `accountChoice: 'create'` settles it without asking; the default 'prompt'
      // hands the choice to the app (error.accountChoice) for resolveAccountChoice().
      if (isGGIDError(error) && error.code === 'account_choice_required') {
        const choice = error.accountChoice ?? (error.cause as GGIDAccountChoice | undefined);
        if (this.config.accountChoice === 'create' && choice) {
          return this.resolveAccountChoice({ ...choice, attempt }, { action: 'create' }, attempt);
        }
      }
      throw error;
    } finally {
      if (this.pendingAttempt === attempt) this.pendingAttempt = null;
    }
  }

  /**
   * Sign in with a username (or e-mail address) and a password, without a browser - the
   * hosted login page's own form, as the Swift SDK's `signIn(username:password:)`:
   * `POST /api/v1/auth/verify` answers a one-time `auth_ticket` (60 s), the authorize
   * endpoint is asked with it - `authorizeRedirect: 'api'` as an API client, `'browser'` in
   * the browser session, exactly as the Apple flow's redirect - and the code is exchanged
   * and stored like every other sign-in. Consent is handled as everywhere else: followed
   * with `automaticallyApproveConsent`, otherwise thrown as `consent_required` with the
   * request on the error (`approveConsent`).
   *
   * Not a session: `mfa_required` (the account needs a code - `error.mfaChallenge`, then
   * `verifyMFA(challenge, code)`; a refused code comes back the same way, so ask again),
   * `password_change_required` (`error.userId`), `auth_ticket_rejected` (the authorize
   * endpoint did not honour the ticket: sign in again), `email_not_verified`,
   * `invalid_credentials` (`error.remainingAttempts`), `account_locked`, `rate_limited`.
   * The password lives in memory for `verifyMFA` alone and is never stored.
   */
  async signInWithPassword(credentials: GGIDPasswordCredentials, mfaCode?: string): Promise<GGIDSession> {
    const username = nonEmpty(credentials?.username);
    // The password is sent as typed - not trimmed.
    const password = credentials?.password;
    if (!username || typeof password !== 'string' || password.length === 0) {
      throw new GGIDError('invalid_request', 'signInWithPassword needs a username (or e-mail address) and a password.');
    }
    const code = nonEmpty(mfaCode);
    const attempt = createAttempt(this.crypto, this.config.redirectUri);
    this.pendingAttempt = attempt;
    try {
      const outcome = await this.verifyPassword(username, password, code);
      if (outcome.kind === 'mfa_required') {
        // The password stays on this instance for verifyMFA(challenge, code) - never in the store, never on the error.
        const challenge: GGIDMFAChallenge = { username, enrollmentRequired: outcome.enrollmentRequired, methods: outcome.methods, attempt };
        this.pendingPassword = { username, password, attempt };
        throw new GGIDError('mfa_required', outcome.message, { status: outcome.status, requestId: outcome.requestId, cause: challenge, mfaChallenge: challenge });
      }
      // Any other outcome ends the pending password: the next try starts with signInWithPassword again.
      this.pendingPassword = null;
      if (outcome.kind === 'password_change_required') {
        throw new GGIDError('password_change_required', undefined, { status: 200, userId: outcome.userId });
      }
      return await this.followAuthorizeRedirect(this.authorizeUrl(attempt, { auth_ticket: outcome.ticket }), attempt);
    } finally {
      if (this.pendingAttempt === attempt) this.pendingAttempt = null;
    }
  }

  /**
   * Complete a password sign-in that answered `mfa_required` (`verifyMFA(_:code:)`): the
   * sign-in runs again with the credentials it was started with and `mfa_code`, through the
   * same authorize step. Takes the challenge the error carried (`error.mfaChallenge`); the
   * password is the one still pending in memory - it is never stored. A refused code is
   * `mfa_required` again, so the app asks once more.
   */
  async verifyMFA(challenge: GGIDMFAChallenge, code: string): Promise<GGIDSession> {
    const pending = this.pendingPassword;
    // The challenge of this very sign-in: the attempt it was issued for, or at least its username.
    const matches = pending !== null && ((challenge.attempt !== undefined && challenge.attempt === pending.attempt) || nonEmpty(challenge.username) === pending.username);
    if (!pending || !matches) {
      throw new GGIDError('invalid_request', 'No password sign-in is waiting for an MFA code; call signInWithPassword() first.');
    }
    if (!nonEmpty(code)) throw new GGIDError('invalid_request', 'verifyMFA needs the MFA code.');
    return this.signInWithPassword({ username: pending.username, password: pending.password }, code);
  }

  /**
   * Complete a sign-in from the callback URL the app received (deep link):
   * verify `state`, exchange the code, check the ID token's `nonce`, store.
   * Uses the attempt the last `signIn*` opened unless one is passed.
   */
  async completeSignIn(callbackUrl: string, attempt?: SignInAttempt): Promise<GGIDSession> {
    const current = attempt ?? this.pendingAttempt;
    if (!current) {
      throw new GGIDError('invalid_request', 'No sign-in attempt is pending; call hostedSignIn() first or pass the attempt.');
    }
    // iOS hands the callback back as `scheme:/path`, `scheme://path` or
    // `scheme:///path`; one spelling before anything is read from it.
    const callback = normaliseCallback(callbackUrl);
    const query = parseQuery(callback);
    if (query.error !== undefined) {
      if (query.error === 'access_denied') {
        throw new GGIDError('social_sign_in_cancelled', query.error_description || 'The person refused the sign-in.');
      }
      throw new GGIDError('invalid_request', [query.error, query.error_description].filter(Boolean).join(': '));
    }
    if (nonEmpty(query.code)) {
      const code = query.code;
      if (query.state !== current.state) throw new GGIDError('invalid_state', 'The callback does not echo this sign-in attempt.');
      return this.exchangeCode(code, current, current.nonce);
    }
    // A callback that carries the tokens itself (a service without the
    // authorization-code flow, or a browser adapter that exchanged the code).
    const fragment = parseFragment(callback);
    if (fragment.error !== undefined) {
      throw new GGIDError('social_sign_in_failed', fragment.error_description || fragment.error, { cause: fragment.error });
    }
    if (nonEmpty(fragment.access_token)) {
      if (fragment.state !== undefined && fragment.state !== current.state) {
        throw new GGIDError('invalid_state', 'The callback does not echo this sign-in attempt.');
      }
      const session = this.sessionFromCallbackValues(fragment, current.provider);
      await this.store.save(session);
      return session;
    }
    throw new GGIDError('decoding_error', 'The callback carries neither a code nor a token.');
  }

  /**
   * Complete a `consent_required` outcome: follow `consentUrl` (the server
   * records the approval and redirects with the code) and exchange the code.
   * The attempt that produced the consent is required - it holds the verifier.
   */
  async approveConsent(consent: GGIDConsentRequest, attempt?: SignInAttempt): Promise<GGIDSession> {
    const current = attempt ?? consent.attempt ?? this.pendingAttempt;
    if (!current) throw new GGIDError('invalid_request', 'The consent has no sign-in attempt; pass the attempt that produced it.');
    if (consent.state !== current.state) throw new GGIDError('invalid_state');
    if (this.config.authorizeRedirect === 'api') return this.followAuthorizeAsApi(consent.consentUrl, current, false);
    const callback = await this.webAuth.open(consent.consentUrl, this.config.redirectUri);
    if (callback === null) throw new GGIDError('social_sign_in_cancelled');
    return this.completeSignIn(callback, current);
  }

  // -------------------------------------------------------------------------
  // Profile, connectors
  // -------------------------------------------------------------------------

  /**
   * The signed-in user's profile (`GET /api/v1/oauth/userinfo`), using - and if
   * necessary refreshing - the stored session. A session created by a social
   * sign-in may hold an auth-service token the OAuth userinfo endpoint does
   * not accept; the profile then comes from `GET /api/v1/auth/me`.
   */
  async userProfile(): Promise<GGIDUserProfile> {
    const session = await this.validSession();
    const response = await this.get(this.url(this.config.endpoints.userInfo), session.accessToken);
    if (response.status === 200) {
      const profile = profileFromUserinfo(parseJsonObject(response.body));
      if (profile) return profile;
    }
    if (session.signInProvider && (response.status === 200 || response.status === 401 || response.status === 403)) {
      return this.authServiceProfile(session.accessToken);
    }
    const common = commonError(response);
    if (common) throw common;
    if (response.status === 401) {
      await this.store.clear();
      throw new GGIDError('session_expired', 'The userinfo endpoint refused the access token.', { status: 401 });
    }
    throw new GGIDError('decoding_error', `The userinfo endpoint answered HTTP ${response.status} without a profile.`, {
      status: response.status,
      requestId: errorInfo(response.body).requestId,
    });
  }

  /** `GET /api/v1/auth/me` - `user_id` / `username` / `email` / `tenant_id`. */
  private async authServiceProfile(bearer: string): Promise<GGIDUserProfile> {
    const response = await this.get(this.url(this.config.endpoints.authMe), bearer);
    const profile = response.status === 200 ? profileFromAuthMe(parseJsonObject(response.body)) : null;
    if (profile) return profile;
    const common = commonError(response);
    if (common) throw common;
    if (response.status === 401) {
      await this.store.clear();
      throw new GGIDError('session_expired', 'The auth service refused the access token.', { status: 401 });
    }
    throw new GGIDError('decoding_error', `The auth service answered HTTP ${response.status} without a profile.`, {
      status: response.status,
      requestId: errorInfo(response.body).requestId,
    });
  }

  /**
   * The tenant's enabled sign-in connectors (`GET /api/v1/auth/social/connectors?client_id=...`),
   * each carrying `native` for this client where the service answers it.
   */
  async socialConnectors(): Promise<GGIDSocialConnector[]> {
    const url = `${this.url(this.config.endpoints.connectors)}?${encodeForm({ client_id: this.config.clientId })}`;
    const response = await this.get(url);
    if (response.status !== 200) {
      const common = commonError(response);
      if (common) throw common;
      const info = errorInfo(response.body);
      throw new GGIDError('invalid_request', info.text || `HTTP ${response.status}`, { status: response.status, requestId: info.requestId });
    }
    const json = parseJsonObject(response.body);
    let list: unknown[] | null = null;
    if (json && Array.isArray(json.connectors)) list = json.connectors;
    else if (!json && response.body.trim().startsWith('[')) {
      try {
        const parsed: unknown = JSON.parse(response.body);
        if (Array.isArray(parsed)) list = parsed;
      } catch {
        list = null;
      }
    }
    if (!list) throw new GGIDError('decoding_error', 'The connectors answer is neither {"connectors": [...]} nor an array.');
    const connectors: GGIDSocialConnector[] = [];
    for (const item of list) {
      if (!item || typeof item !== 'object') continue;
      const record = item as Record<string, unknown>;
      const id = typeof record.id === 'string' ? record.id : typeof record.provider === 'string' ? record.provider : undefined;
      if (!id) continue;
      connectors.push({
        id,
        name: typeof record.name === 'string' ? record.name : id,
        provider: typeof record.provider === 'string' ? record.provider : id,
        icon: typeof record.icon === 'string' ? record.icon : undefined,
        native: typeof record.native === 'boolean' ? record.native : undefined,
      });
    }
    return connectors;
  }

  // -------------------------------------------------------------------------
  // Sign-out, account deletion
  // -------------------------------------------------------------------------

  /**
   * Sign out: revoke the refresh token, then the access token (RFC 7009), and
   * drop the stored session. The report says what the server confirmed -
   * `false` means the token may outlive the sign-out, e.g. offline. Never throws.
   * Single-flight per client key: a second instance signing the same client out
   * at the same time awaits this revocation instead of sending the tokens again.
   */
  async signOut(): Promise<GGIDSignOutReport> {
    const key = this.clientKey();
    const joined = signOutsInFlight.get(key);
    if (joined) {
      const report = await joined;
      // Another instance signed this client out. Same store: nothing is left.
      // A separate copy of the session: sign that one out too.
      if (!(await this.loadMatchingSession().catch(() => null))) {
        this.pendingAttempt = null;
        return report;
      }
    }
    signOutsInProgress.add(key);
    try {
      const own = this.signOutLocked();
      signOutsInFlight.set(key, own);
      forgetWhenSettled(signOutsInFlight, key, own);
      return await own;
    } finally {
      signOutsInProgress.delete(key);
    }
  }

  private async signOutLocked(): Promise<GGIDSignOutReport> {
    // A refresh in flight rotates the token this sign-out is about to revoke: let
    // it finish (bounded), so the revocation reaches the tokens that are current.
    await this.settleRefreshes();
    signOutEpochs.set(this.clientKey(), signOutEpoch(this.clientKey()) + 1);
    // A password sign-in waiting for its MFA code ends with the sign-out - also when no session is stored yet.
    this.pendingPassword = null;
    const session = await this.loadMatchingSession().catch(() => null);
    if (!session) return { accessTokenRevoked: false, refreshTokenRevoked: false };
    let refreshTokenRevoked = false;
    const refresh = nonEmpty(session.refreshToken);
    if (refresh) {
      refreshTokenRevoked = await this.revoke(refresh, 'refresh_token').catch(() => false);
    }
    const accessTokenRevoked = await this.revoke(session.accessToken, 'access_token').catch(() => false);
    await Promise.resolve(this.store.clear()).catch(() => undefined);
    this.pendingAttempt = null;

    return { accessTokenRevoked, refreshTokenRevoked };
  }

  /** Awaits the refresh calls of this client key - for at most `fetchTimeoutMs` where that is positive. A refresh that outlives this wait is caught by the sign-out epoch: it does not store its answer. */
  private async settleRefreshes(): Promise<void> {
    const flights = refreshesPerClient.get(this.clientKey());
    if (!flights || flights.size === 0) return;
    const waiting = Promise.allSettled([...flights]);
    // The wait is bounded even when requests have no timeout: a refresh that hangs must not hold the
    // sign-out (and every session call of this instance behind it) for good.
    const configured = this.config.fetchTimeoutMs;
    const limit = configured > 0 ? configured : SIGN_OUT_WAIT_CEILING_MS;
    let cancelTimer: (() => void) | undefined;
    try {
      const timeout = new Promise<void>((resolve) => {
        cancelTimer = afterMilliseconds(limit, () => resolve());
      });
      await Promise.race([waiting, timeout]);
    } finally {
      // The refresh answered first: the timer is not left to fire after the sign-out (jest: open handle).
      cancelTimer?.();
    }
  }

  /**
   * Revoke one token at `POST /oauth/revoke`. `true` when the server accepted
   * the revocation, `false` when the token was already ineffective.
   * Transport, rate-limit and server errors propagate.
   */
  async revoke(token: string, type: 'refresh_token' | 'access_token'): Promise<boolean> {
    const response = await this.postForm(this.url(this.config.endpoints.revoke), {
      token,
      token_type_hint: type,
      client_id: this.config.clientId,
    });
    switch (response.status) {
      case 200:
        return true;
      case 400:
        return false;
      default: {
        const common = commonError(response);
        if (common) throw common;
        throw new GGIDError('invalid_request', `HTTP ${response.status}`, { status: response.status });
      }
    }
  }

  /**
   * Deletes the signed-in account after proving ownership, and clears the
   * stored session once the account is gone.
   *
   *   POST /api/v1/auth/account/delete  {"confirm": "DELETE", "password": ...}
   *   POST /api/v1/auth/account/delete  {"confirm": "DELETE", "apple_code": ..., "client_id": ...}
   *
   * With neither `password` nor `appleCode`, the platform's "Sign in with
   * Apple" sheet is shown once more and its code is the proof.
   */
  async deleteAccount(proof: { password?: string; appleCode?: string } = {}): Promise<void> {
    const body: Record<string, unknown> = { confirm: 'DELETE' };
    const password = nonEmpty(proof.password);
    if (password) {
      body.password = password;
    } else {
      const appleCode = nonEmpty(proof.appleCode) ?? (await this.freshAppleCode());
      body.apple_code = appleCode;
      body.client_id = this.config.clientId;
    }
    const session = await this.validSession();
    const response = await this.postJson(this.url(this.config.endpoints.accountDelete), body, session.accessToken);
    if (response.status === 200) {
      signOutEpochs.set(this.clientKey(), signOutEpoch(this.clientKey()) + 1);
      await this.store.clear();
      return;
    }
    const error = accountDeletionError(response);
    if (error.code === 'session_expired') {
      signOutEpochs.set(this.clientKey(), signOutEpoch(this.clientKey()) + 1);
      await Promise.resolve(this.store.clear()).catch(() => undefined);
    }
    throw error;
  }

  private async freshAppleCode(): Promise<string> {
    if (!this.appleAuth) throw new GGIDError('apple_sign_in_unavailable', 'deleteAccount needs proof.password or proof.appleCode.');
    const credential = await this.appleAuth.requestCredential();
    if (!credential) throw new GGIDError('social_sign_in_cancelled');
    const code = nonEmpty(credential.authorizationCode);
    if (!code) throw new GGIDError('apple_sign_in_unavailable', 'The Sign in with Apple sheet returned no authorization code.');
    return code;
  }

  // -------------------------------------------------------------------------
  // Internals: transport
  // -------------------------------------------------------------------------

  private url(path: string): string {
    if (/^[A-Za-z][A-Za-z0-9+.\-]*:\/\//.test(path)) return path;
    return `${this.config.issuer}${path.startsWith('/') ? path : `/${path}`}`;
  }

  private authorizeUrl(attempt: SignInAttempt, extra: Record<string, string> = {}): string {
    // AuthorizationCodeFlow.authorizationCodeSignIn - with `auth_ticket` (a password sign-in's
    // ticket) or without it: the hosted login page.
    const params = encodeForm({
      response_type: 'code',
      client_id: this.config.clientId,
      redirect_uri: attempt.redirectUri,
      scope: this.config.scopes.join(' '),
      state: attempt.state,
      nonce: attempt.nonce,
      code_challenge: attempt.challenge,
      code_challenge_method: 'S256',
      ...extra,
    });
    return `${this.url(this.config.endpoints.authorize)}?${params}`;
  }

  /** `AuthorizationCodeFlow.verify`: `POST /api/v1/auth/verify` - the credential check the hosted login page performs; `tenant_id` beside the header, as the Swift SDK sends it. */
  private async verifyPassword(username: string, password: string, mfaCode: string | undefined): Promise<VerifyOutcome> {
    const body: Record<string, unknown> = { username, password, tenant_id: this.config.tenantId };
    if (mfaCode) body.mfa_code = mfaCode;
    const response = await this.postJson(this.url(this.config.endpoints.authVerify), body);
    return parseVerifyResponse(response, { mfaCodeSupplied: !!mfaCode });
  }

  /** `SocialSignIn.socialSignInRequest`: `GET /api/v1/auth/social/{provider}?...`. */
  private socialStartUrl(attempt: SignInAttempt, provider: string): string {
    const params = encodeForm({
      redirect_uri: attempt.redirectUri,
      tenant_id: this.config.tenantId,
      client_id: this.config.clientId,
      code_challenge: attempt.challenge,
      code_challenge_method: 'S256',
      scope: this.config.scopes.join(' ') || undefined,
      state: attempt.state,
      nonce: attempt.nonce,
    });
    return `${this.url(`${this.config.endpoints.socialStart}/${encodeURIComponent(provider)}`)}?${params}`;
  }

  /** Open the browser session and complete whatever comes back; `null` when dismissed. */
  private async openAndComplete(url: string, attempt: SignInAttempt): Promise<GGIDSession | null> {
    this.pendingAttempt = attempt;
    try {
      const callback = await this.webAuth.open(url, this.config.redirectUri);
      if (callback === null) return null;
      try {
        return await this.completeSignIn(callback, attempt);
      } catch (error) {
        if (isGGIDError(error) && error.code === 'social_sign_in_cancelled') return null;
        throw error;
      }
    } finally {
      if (this.pendingAttempt === attempt) this.pendingAttempt = null;
    }
  }

  /**
   * `AppleNativeSignIn.appleNativeFinish`: post the sheet's code and read the
   * service's answer - a redirect to follow, or a pending account choice.
   */
  private async appleNativeFinish(credential: GGIDAppleCredential, code: string, attempt: SignInAttempt): Promise<GGIDSession> {
    const user: Record<string, string> = {};
    const fullName = credential.fullName;
    const givenName = nonEmpty(typeof fullName === 'object' && fullName ? (fullName.givenName ?? undefined) : undefined);
    const familyName = nonEmpty(typeof fullName === 'object' && fullName ? (fullName.familyName ?? undefined) : undefined);
    if (givenName) user.first_name = givenName;
    if (familyName) user.last_name = familyName;

    const body: Record<string, unknown> = {
      code,
      client_id: this.config.clientId,
      redirect_uri: attempt.redirectUri,
      code_challenge: attempt.challenge,
      code_challenge_method: 'S256',
      state: attempt.state,
      nonce: attempt.nonce,
    };
    if (Object.keys(user).length > 0) body.user = user;
    if (this.config.scopes.length > 0) body.scope = this.config.scopes.join(' ');

    const response = await this.postJson(this.url(this.config.endpoints.socialAppleNative), body);
    const json = parseJsonObject(response.body);
    if (appleNativeUnavailable(response, json)) throw new AppleNativeUnavailable('The service has no native Sign in with Apple for this client.');

    if (response.status !== 200 || !isJsonResponse(response) || !json) {
      const common = commonError(response);
      if (common) throw common;
      const info = errorInfo(response.body);
      if (info.errorCode === 'invalid_code') {
        // The sheet's code expired or was used: the sheet has to be shown again.
        throw new GGIDError('social_sign_in_failed', 'The Sign in with Apple code was refused.', { cause: 'invalid_code', status: response.status });
      }
      throw new GGIDError('invalid_request', info.text || `HTTP ${response.status}`, { status: response.status, requestId: info.requestId });
    }

    if (typeof json.redirect === 'string' && json.redirect.length > 0) {
      return this.followAuthorizeRedirect(json.redirect, attempt);
    }
    const choice = json.account_choice;
    if (choice && typeof choice === 'object' && typeof (choice as Record<string, unknown>).state === 'string') {
      const record = choice as Record<string, unknown>;
      const pending: GGIDAccountChoice = {
        email: typeof record.email === 'string' ? record.email : undefined,
        name: typeof record.name === 'string' ? record.name : undefined,
        expiresIn: typeof record.expires_in === 'number' ? record.expires_in : 0,
        state: record.state as string,
        attempt,
      };
      throw new GGIDError('account_choice_required', 'The Apple Account belongs to no account yet.', { status: 200, cause: pending, accountChoice: pending });
    }
    throw new GGIDError('decoding_error', 'The native Sign in with Apple answer carries neither a redirect nor an account choice.');
  }

  /**
   * `AppleNativeSignIn.resolveAccountChoice`: settle a pending account choice
   * (`account_choice_required`) - create the account, or bind it to an existing
   * one - then follow the redirect the service answers with. The attempt that
   * produced the choice is required; it is on the choice (`error.accountChoice`)
   * and on the error's `cause`.
   *
   * A bind sends `mfa_code` - the field the server reads (`mfaCode` is accepted
   * as a synonym). The server's answer is mapped by its `error_code`:
   * `invalid_credentials`, `invalid_mfa`, `account_locked`, `email_taken`,
   * `email_not_verified`, `mfa_required` (403 + `mfa_required: true`, the choice
   * to settle again with the code on `error.accountChoice`), `already_linked`,
   * `password_not_set`, `invalid_state`, `rate_limited`.
   */
  async resolveAccountChoice(
    choice: GGIDAccountChoice,
    action: GGIDAccountChoiceAction,
    attempt: SignInAttempt | undefined = choice.attempt ?? this.pendingAttempt ?? undefined,
  ): Promise<GGIDSession> {
    if (!attempt) throw new GGIDError('invalid_request', 'The account choice has no sign-in attempt; pass the attempt that produced it.');
    const body: Record<string, unknown> = { state: choice.state, action: action.action };
    if (action.action === 'bind') {
      body.username = action.username;
      body.password = action.password;
      const mfaCode = nonEmpty(action.mfa_code) ?? nonEmpty(action.mfaCode);
      if (mfaCode) body.mfa_code = mfaCode;
    }
    const response = await this.postJson(this.url(this.config.endpoints.socialProvision), body);
    const json = parseJsonObject(response.body);
    if (response.status !== 200 || !isJsonResponse(response) || !json) {
      throw provisionError(response, choice);
    }
    const redirect = nonEmpty(typeof json.redirect === 'string' ? json.redirect : undefined);
    if (!redirect) throw new GGIDError('decoding_error', 'The account choice answer carries no redirect.', { status: 200 });
    return this.followAuthorizeRedirect(redirect, attempt);
  }

  /**
   * `followAppleRedirect` / `authorizationCodeSignIn`: the authorize endpoint's redirect
   * carries the code - after the Sign in with Apple sheet, an account choice, or a password
   * sign-in's `auth_ticket`. `authorizeRedirect: 'api'` asks for it without a browser
   * (`followAuthorizeAsApi`). `'browser'` (default): React Native's `fetch` follows redirects
   * itself and fails on a custom scheme, so the hop goes through the browser session, which
   * hands the callback URL back - and renders a consent page where one is needed.
   */
  private async followAuthorizeRedirect(url: string, attempt: SignInAttempt): Promise<GGIDSession> {
    const absolute = absoluteUrl(url, this.config.issuer);
    if (this.config.authorizeRedirect === 'api') return this.followAuthorizeAsApi(absolute, attempt, true);
    const callback = await this.webAuth.open(absolute, this.config.redirectUri);
    if (callback === null) throw new GGIDError('social_sign_in_cancelled');
    return this.completeSignIn(callback, attempt);
  }

  /**
   * `followAuthorizeAsApi`: the authorize redirect - or a consent approval - followed as an API
   * client: `GET` with `response_mode=json` and `Accept: application/json`, no browser. The service
   * answers the client's callback URL in JSON (`{"status":"authorized","redirect":...}`), a
   * `consent_required` it still needs, or - where the runtime honours `redirect: 'manual'` - the 3xx
   * itself. React Native cannot read a 3xx `Location`, which is why `'api'` asks for the JSON answer.
   * A consent the account
   * has not given yet is followed when `automaticallyApproveConsent`; otherwise it is thrown as
   * `consent_required`, with the request on the error, for the app to settle (`approveConsent`).
   */
  private async followAuthorizeAsApi(url: string, attempt: SignInAttempt, consentAllowed: boolean): Promise<GGIDSession> {
    const response = await this.send({ method: 'GET', url: withResponseModeJson(url) });
    const outcome = parseAuthorizeResponse(response, { fallbackState: attempt.state, issuer: this.config.issuer, defaultScopes: this.config.scopes, attempt, redirectUri: this.config.redirectUri });
    switch (outcome.kind) {
      case 'ticket_rejected':
        throw new GGIDError('auth_ticket_rejected', undefined, { status: response.status });
      case 'consent':
        if (!consentAllowed) throw new GGIDError('decoding_error', 'The consent approval asks for a consent again.', { status: response.status });
        if (!this.config.automaticallyApproveConsent) {
          throw new GGIDError('consent_required', undefined, { status: response.status, cause: outcome.consent, consent: outcome.consent });
        }
        return this.followAuthorizeAsApi(outcome.consent.consentUrl, attempt, false);
      case 'code':
        if (outcome.state !== attempt.state) throw new GGIDError('invalid_state');
        return this.exchangeCode(outcome.code, attempt, attempt.nonce);
    }
  }

  /** `exchangeCode`: `POST /oauth/token` with the code and the PKCE verifier, then the nonce check. */
  private async exchangeCode(code: string, attempt: SignInAttempt, expectedNonce: string | undefined): Promise<GGIDSession> {
    const response = await this.postForm(this.url(this.config.endpoints.token), {
      grant_type: 'authorization_code',
      code,
      redirect_uri: attempt.redirectUri,
      client_id: this.config.clientId,
      code_verifier: attempt.verifier,
    });
    let token: GGIDTokenResponse | null = null;
    if (response.status === 200) {
      token = parseTokenResponse(response.body);
      if (!token) throw new GGIDError('decoding_error', 'The token endpoint answered HTTP 200 without a token.', { status: 200 });
    }
    if (!token) {
      const common = commonError(response);
      if (common) throw common;
      const info = errorInfo(response.body);
      if (info.code === 'invalid_client') {
        throw new GGIDError('invalid_client', info.text || 'invalid_client', { status: response.status, requestId: info.requestId });
      }
      // invalid_grant: the code expired (10 min), was already used, or the PKCE
      // verifier / redirect_uri did not match. Signing in again is the remedy.
      throw new GGIDError('auth_ticket_rejected', 'The authorization code was refused.', {
        status: response.status,
        requestId: info.requestId,
        cause: info.code ? new GGIDError('invalid_grant', info.text || info.code) : undefined,
      });
    }
    const session = this.makeSession(token, null, attempt.provider);
    if (expectedNonce && session.idToken) {
      const claims = decodeIdTokenClaims(session.idToken);
      if (claims?.nonce !== undefined && claims.nonce !== expectedNonce) {
        throw new GGIDError('invalid_nonce', 'The ID token does not echo the sign-in attempt.');
      }
    }
    await this.store.save(session);
    return session;
  }

  // -------------------------------------------------------------------------
  // Internals: session
  // -------------------------------------------------------------------------

  /** `loadMatchingSession`: only a session of this client and tenant. */
  private async loadMatchingSession(): Promise<GGIDSession | null> {
    let session: GGIDSession | null = null;
    try {
      session = await this.store.load();
    } catch (error) {
      throw new GGIDError('storage_error', 'The stored session could not be read.', { cause: error });
    }
    if (!session || !nonEmpty(session.accessToken)) return null;
    if (session.clientId !== this.config.clientId || session.tenantId !== this.config.tenantId) return null;
    return session;
  }

  private isExpired(session: GGIDSession, now: number): boolean {
    return now >= session.expiresAt;
  }

  private isExpiring(session: GGIDSession, now: number): boolean {
    return now + REFRESH_SKEW_SECONDS * 1000 >= session.expiresAt;
  }

  private isIdTokenExpired(session: GGIDSession, now: number): boolean {
    return session.idTokenExpiresAt !== undefined && now >= session.idTokenExpiresAt;
  }

  private isIdTokenExpiring(session: GGIDSession, now: number): boolean {
    return session.idTokenExpiresAt !== undefined && now + REFRESH_SKEW_SECONDS * 1000 >= session.idTokenExpiresAt;
  }

  /** `makeSession`: a token response becomes a session; a refresh carries over what the answer omits. */
  private makeSession(token: GGIDTokenResponse, previous: GGIDSession | null, signInProvider: string | undefined): GGIDSession {
    const idToken = nonEmpty(token.id_token) ?? previous?.idToken;
    const claims = idToken ? decodeIdTokenClaims(idToken) : null;
    const sameIdToken = previous?.idToken !== undefined && previous.idToken === idToken;
    const session: GGIDSession = {
      accessToken: token.access_token,
      expiresAt: this.now() + Math.max(expiresInSeconds(token.expires_in), 0) * 1000,
      clientId: this.config.clientId,
      tenantId: this.config.tenantId,
    };
    const refreshToken = nonEmpty(token.refresh_token) ?? previous?.refreshToken;
    if (refreshToken) session.refreshToken = refreshToken;
    if (idToken) session.idToken = idToken;
    if (claims?.expiresAt !== undefined) session.idTokenExpiresAt = claims.expiresAt * 1000;
    else if (sameIdToken && previous?.idTokenExpiresAt !== undefined) session.idTokenExpiresAt = previous.idTokenExpiresAt;
    const scope = nonEmpty(token.scope) ?? previous?.scope ?? this.config.scopes.join(' ');
    if (scope) session.scope = scope;
    const provider = signInProvider ?? previous?.signInProvider;
    if (provider) session.signInProvider = provider;
    const sub = claims?.sub ?? (sameIdToken ? previous?.sub : undefined);
    if (sub) session.sub = sub;
    return session;
  }

  /** A callback that carries the tokens itself (`session(fromSocialCallback:)`). */
  private sessionFromCallbackValues(values: Record<string, string>, provider: string | undefined): GGIDSession {
    const accessToken = values.access_token as string;
    const idToken = nonEmpty(values.id_token);
    const idClaims = idToken ? decodeIdTokenClaims(idToken) : null;
    const accessClaims = decodeJwt(accessToken) ? decodeIdTokenClaims(accessToken) : null;
    const expiresAtSeconds = idClaims?.expiresAt ?? accessClaims?.expiresAt;
    const expiresIn = Number(values.expires_in);
    const session: GGIDSession = {
      accessToken,
      expiresAt: expiresAtSeconds !== undefined ? expiresAtSeconds * 1000 : this.now() + (Number.isFinite(expiresIn) && expiresIn > 0 ? expiresIn : 3600) * 1000,
      clientId: this.config.clientId,
      tenantId: this.config.tenantId,
    };
    const refreshToken = nonEmpty(values.refresh_token);
    if (refreshToken) session.refreshToken = refreshToken;
    if (idToken) session.idToken = idToken;
    if (idClaims?.expiresAt !== undefined) session.idTokenExpiresAt = idClaims.expiresAt * 1000;
    const scope = nonEmpty(values.scope);
    if (scope) session.scope = scope;
    const signInProvider = nonEmpty(values.provider) ?? provider ?? 'social';
    session.signInProvider = signInProvider;
    if (idClaims?.sub ?? accessClaims?.sub) session.sub = (idClaims?.sub ?? accessClaims?.sub) as string;
    return session;
  }

  // -------------------------------------------------------------------------
  // Internals: request plumbing (APIClient.send)
  // -------------------------------------------------------------------------

  /**
   * `APIClient.send`: the common headers, then the transport - with a timeout.
   * After `timeoutMs` (`config.fetchTimeoutMs`, default 20 s, unless the caller
   * names another - the token refresh has `refreshTimeoutMs`) the request fails
   * as `network_error`; where the runtime has an `AbortController` the transport
   * receives the aborted `signal` so the underlying call is released too.
   */
  private async send(request: GGIDHttpRequest, bearer?: string, timeoutMs: number = this.config.fetchTimeoutMs): Promise<GGIDHttpResponse> {
    const headers: Record<string, string> = {
      Accept: 'application/json',
      ...(request.headers ?? {}),
      'X-Tenant-ID': this.config.tenantId,
      'Accept-Language': this.config.locale,
      'User-Agent': USER_AGENT,
    };
    if (bearer) headers.Authorization = `Bearer ${bearer}`;
    const controller = createAbortController();
    const req: GGIDHttpRequest = controller ? { ...request, headers, signal: controller.signal } : { ...request, headers };

    let work: Promise<GGIDHttpResponse>;
    try {
      work = Promise.resolve(this.transport.request(req));
    } catch (error) {
      throw asNetworkError(error);
    }

    if (!(timeoutMs > 0)) {
      // No timeout: the transport's own failure is still reported as network_error.
      try {
        return await work;
      } catch (error) {
        throw asNetworkError(error);
      }
    }

    let timedOut = false;
    let cancelTimer = (): void => undefined;
    const timeout = new Promise<never>((_resolve, reject) => {
      cancelTimer = afterMilliseconds(timeoutMs, () => {
        timedOut = true;
        controller?.abort();
        reject(new GGIDError('network_error', `The request timed out after ${timeoutMs} ms (${request.method} ${request.url.split('?')[0]}).`));
      });
    });
    try {
      return await Promise.race([work, timeout]);
    } catch (error) {
      // The timeout's own error passes as is; a late abort rejection of `work` is already handled by the race.
      throw timedOut && isGGIDError(error) ? error : asNetworkError(error);
    } finally {
      cancelTimer();
    }
  }

  private get(url: string, bearer?: string): Promise<GGIDHttpResponse> {
    return this.send({ method: 'GET', url }, bearer);
  }

  private postForm(url: string, form: Record<string, string | undefined>, bearer?: string, timeoutMs?: number): Promise<GGIDHttpResponse> {
    return this.send(
      { method: 'POST', url, headers: { 'Content-Type': 'application/x-www-form-urlencoded' }, body: encodeForm(form) },
      bearer,
      timeoutMs,
    );
  }

  private postJson(url: string, json: Record<string, unknown>, bearer?: string): Promise<GGIDHttpResponse> {
    return this.send({ method: 'POST', url, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(json) }, bearer);
  }
}

// ---------------------------------------------------------------------------
// Parsing
// ---------------------------------------------------------------------------

function expiresInSeconds(value: number | string | undefined): number {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.length > 0) {
    const n = Number(value);
    if (Number.isFinite(n)) return n;
  }
  return 0;
}

/** A finite number where the body has one (`remaining_attempts`, `retry_after`), as a number or a numeric string. */
function finiteNumber(value: unknown): number | undefined {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.length > 0) {
    const n = Number(value);
    if (Number.isFinite(n)) return n;
  }
  return undefined;
}

/** `TokenResponse`: `access_token` required, `expires_in` as a number or numeric string. */
export function parseTokenResponse(body: string): GGIDTokenResponse | null {
  const json = parseJsonObject(body);
  if (!json || typeof json.access_token !== 'string' || json.access_token.length === 0) return null;
  const token: GGIDTokenResponse = { access_token: json.access_token };
  if (typeof json.token_type === 'string') token.token_type = json.token_type;
  const expiresIn = json.expires_in;
  token.expires_in = typeof expiresIn === 'number' || typeof expiresIn === 'string' ? expiresIn : 0;
  if (typeof json.refresh_token === 'string') token.refresh_token = json.refresh_token;
  if (typeof json.id_token === 'string') token.id_token = json.id_token;
  if (typeof json.scope === 'string') token.scope = json.scope;
  return token;
}

/** `AppleNativeSignIn.appleNativeUnavailable`: answers that mean "no native Sign in with Apple here". */
export function appleNativeUnavailable(response: GGIDHttpResponse, json: Record<string, unknown> | null): boolean {
  const code = json?.error_code;
  const error = json?.error;
  switch (response.status) {
    case 300:
    case 301:
    case 302:
    case 303:
    case 304:
    case 305:
    case 306:
    case 307:
    case 308:
    case 404:
    case 405:
      return true;
    case 403:
      return code === 'native_not_enabled';
    case 400:
      return code === 'invalid_request' && typeof error === 'string' && /no native sign-in/i.test(error);
    default:
      return false;
  }
}

/**
 * The provision endpoint's answer, as a `GGIDError` named by the server's
 * `error_code` (`AppleNativeSignIn.accountChoiceError`): the body is
 * `{"error": message, "error_code": code}` (+ `mfa_required`). The pending
 * choice rides along as `accountChoice`, so the app can settle it again.
 */
export function provisionError(response: GGIDHttpResponse, choice: GGIDAccountChoice): GGIDError {
  const common = commonError(response);
  if (common) return common;
  const json = parseJsonObject(response.body);
  const info = errorInfo(response.body);
  // `error` carries the server's sentence here, `error_code` the stable code.
  const text = (typeof json?.error === 'string' && json.error ? json.error : info.text) || `HTTP ${response.status}`;
  const details = { status: response.status, requestId: info.requestId, retryAfterSeconds: retryAfterSeconds(response.headers), accountChoice: choice };
  if (response.status === 403 && json?.mfa_required === true) {
    return new GGIDError('mfa_required', text, { ...details, cause: choice });
  }
  switch (info.errorCode) {
    case 'mfa_required':
      return new GGIDError('mfa_required', text, { ...details, cause: choice });
    case 'invalid_credentials':
    case 'invalid_mfa':
    case 'account_locked':
    case 'email_taken':
    case 'email_not_verified':
    case 'password_not_set':
      return new GGIDError(info.errorCode, text, details);
    case 'already_linked':
      return new GGIDError('social_sign_in_failed', text, { ...details, cause: 'already_linked' });
    case 'invalid_state':
      return new GGIDError('invalid_state', text, details);
    default:
      break;
  }
  if (response.status === 400 || response.status === 404) {
    // Without a stable code: the choice expired, the sheet has to be shown again.
    return new GGIDError('invalid_state', text, details);
  }
  return new GGIDError('invalid_request', text, details);
}

/** `AccountDeletion.accountDeletionError`. */
export function accountDeletionError(response: GGIDHttpResponse): GGIDError {
  const common = commonError(response);
  if (common) return common;
  const info = errorInfo(response.body);
  // Without a stable code a 401 is about the session, not the proof.
  if (response.status === 401 && !info.errorCode) {
    return new GGIDError('session_expired', 'The session is no longer valid.', { status: 401, requestId: info.requestId });
  }
  const details = { status: response.status, requestId: info.requestId };
  switch (info.errorCode) {
    case 'reauthentication_required':
    case 'reauth_required':
      return new GGIDError('reauthentication_required', info.text || info.errorCode, details);
    case 'password_not_set':
      return new GGIDError('password_not_set', 'This account has no password; prove ownership with Sign in with Apple.', details);
    case 'password_verification_failed':
      return new GGIDError('invalid_credentials', 'The password was not accepted.', details);
    case 'apple_verification_failed':
      return new GGIDError('social_sign_in_failed', 'The Apple Account is not the account\'s own.', { ...details, cause: 'apple_verification_failed' });
    case 'invalid_code':
      return new GGIDError('social_sign_in_failed', 'The Sign in with Apple code was refused.', { ...details, cause: 'invalid_code' });
    case 'native_not_enabled':
      return new GGIDError('social_sign_in_unavailable', 'Native Sign in with Apple is not enabled for this client.', details);
    default:
      return new GGIDError('invalid_request', info.text || `HTTP ${response.status}`, details);
  }
}

function stringList(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const list = value.filter((v): v is string => typeof v === 'string');
  return list.length > 0 ? list : undefined;
}

function boolOrUndefined(value: unknown): boolean | undefined {
  if (typeof value === 'boolean') return value;
  if (value === 'true') return true;
  if (value === 'false') return false;
  return undefined;
}

function profileFromUserinfo(json: Record<string, unknown> | null): GGIDUserProfile | null {
  if (!json || typeof json.sub !== 'string' || json.sub.length === 0) return null;
  const profile: GGIDUserProfile = { sub: json.sub };
  const username = nonEmpty(json.preferred_username as string) ?? nonEmpty(json.username as string);
  if (username) profile.username = username;
  const name = nonEmpty(json.name as string);
  if (name) profile.name = name;
  const email = nonEmpty(json.email as string);
  if (email) profile.email = email;
  const emailVerified = boolOrUndefined(json.email_verified);
  if (emailVerified !== undefined) profile.emailVerified = emailVerified;
  const roles = stringList(json.roles) ?? stringList(json.role);
  if (roles) profile.roles = roles;
  const permissions = stringList(json.permissions);
  if (permissions) profile.permissions = permissions;
  const picture = nonEmpty(json.picture as string);
  if (picture) profile.picture = picture;
  return profile;
}

/** `/api/v1/auth/me` answers `user_id` / `username` / `email` / `tenant_id` (`name`, `roles`, `permissions`, `avatar_url` where present). */
function profileFromAuthMe(json: Record<string, unknown> | null): GGIDUserProfile | null {
  if (!json) return null;
  const sub = nonEmpty(json.sub as string) ?? nonEmpty(json.user_id as string) ?? nonEmpty(json.id as string);
  if (!sub) return null;
  const profile: GGIDUserProfile = { sub };
  const username = nonEmpty(json.username as string) ?? nonEmpty(json.preferred_username as string);
  if (username) profile.username = username;
  const name = nonEmpty(json.name as string) ?? nonEmpty(json.display_name as string);
  if (name) profile.name = name;
  const email = nonEmpty(json.email as string);
  if (email) profile.email = email;
  const emailVerified = boolOrUndefined(json.email_verified);
  if (emailVerified !== undefined) profile.emailVerified = emailVerified;
  const roles = stringList(json.roles) ?? stringList(json.role);
  if (roles) profile.roles = roles;
  const permissions = stringList(json.permissions);
  if (permissions) profile.permissions = permissions;
  const picture = nonEmpty(json.picture as string) ?? nonEmpty(json.avatar_url as string);
  if (picture) profile.picture = picture;
  return profile;
}
