/**
 * Test harness: a scripted transport, store, browser session and Apple sheet.
 * Every request the client makes is recorded, so tests assert exact shapes.
 */

import { createMemoryStore } from '../src/adapters/memoryStore';
import { createNodeCrypto } from '../src/adapters/nodeCrypto';
import { GGIDClient } from '../src/client';
import { encodeForm, parseForm, parseQuery } from '../src/form';
import { bytesToBase64url, utf8Encode } from '../src/base64url';
import {
  GGIDAppleAuthSession,
  GGIDAppleCredential,
  GGIDClientDeps,
  GGIDConfig,
  GGIDHttpRequest,
  GGIDHttpResponse,
  GGIDSession,
  GGIDSessionStore,
  GGIDTokenResponse,
  GGIDWebAuthSession,
} from '../src/types';

export const REDIRECT_URI = 'gg.ai.chat:/oauth/callback';
export const ISSUER = 'https://auth.ggid.dev';
export const CONFIG: GGIDConfig = { clientId: 'client-123', redirectUri: REDIRECT_URI };
export const NOW = 1_700_000_000_000;

export function jsonResponse(status: number, body: unknown, headers: Record<string, string> = {}): GGIDHttpResponse {
  return {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
    body: typeof body === 'string' ? body : JSON.stringify(body),
  };
}

export function textResponse(status: number, body: string, headers: Record<string, string> = {}): GGIDHttpResponse {
  return { status, headers: { 'Content-Type': 'text/html', ...headers }, body };
}

export function redirectResponse(location: string): GGIDHttpResponse {
  return { status: 302, headers: { Location: location }, body: '' };
}

type Handler = (req: GGIDHttpRequest) => GGIDHttpResponse | undefined | Promise<GGIDHttpResponse | undefined>;

/** Records every request; answers from the handlers, most recent first. */
export class FakeTransport {
  readonly calls: GGIDHttpRequest[] = [];
  private readonly handlers: Handler[] = [];

  respond(handler: Handler): this {
    this.handlers.unshift(handler);
    return this;
  }

  respondTo(match: { method?: string; urlIncludes?: string; url?: string }, response: GGIDHttpResponse | Promise<GGIDHttpResponse> | ((req: GGIDHttpRequest) => GGIDHttpResponse | Promise<GGIDHttpResponse>)): this {
    return this.respond((req) => {
      if (match.method && req.method !== match.method) return undefined;
      if (match.urlIncludes && !req.url.includes(match.urlIncludes)) return undefined;
      if (match.url && req.url !== match.url) return undefined;
      return typeof response === 'function' ? response(req) : response;
    });
  }

  failWith(match: { urlIncludes?: string }, error: Error): this {
    return this.respond((req) => {
      if (match.urlIncludes && !req.url.includes(match.urlIncludes)) return undefined;
      throw error;
    });
  }

  async request(req: GGIDHttpRequest): Promise<GGIDHttpResponse> {
    this.calls.push(req);
    for (const handler of this.handlers) {
      const response = await handler(req);
      if (response) return response;
    }
    throw new Error(`Unexpected request ${req.method} ${req.url}`);
  }

  toCalls(): GGIDHttpRequest[] {
    return this.calls;
  }

  callsTo(urlIncludes: string): GGIDHttpRequest[] {
    return this.calls.filter((call) => call.url.includes(urlIncludes));
  }

  count(urlIncludes: string): number {
    return this.callsTo(urlIncludes).length;
  }
}

export function formOf(req: GGIDHttpRequest): Record<string, string> {
  return parseForm(typeof req.body === 'string' ? req.body : '');
}

export function jsonOf(req: GGIDHttpRequest): Record<string, unknown> {
  return JSON.parse(typeof req.body === 'string' ? req.body : '{}') as Record<string, unknown>;
}

export function headersOf(req: { headers?: Record<string, string> }): Record<string, string> {
  return req.headers ?? {};
}

type WebAuthAnswer = string | null | ((url: string, redirectUri: string) => string | null);

/** Opens record; answers come from a script, in order. */
export class ScriptedWebAuth implements GGIDWebAuthSession {
  /** Each `open(url, redirectUri)`: the URL opened and the redirect URI the session was told to come back to. */
  readonly opened: Array<{ url: string; redirectUri: string }> = [];
  constructor(private readonly answers: WebAuthAnswer[] = []) {}

  async open(url: string, redirectUri: string): Promise<string | null> {
    this.opened.push({ url, redirectUri });
    const answer = this.answers.shift();
    if (answer === undefined) throw new Error('ScriptedWebAuth has no answer left.');
    return typeof answer === 'function' ? answer(url, redirectUri) : answer;
  }
}

export class ScriptedAppleAuth implements GGIDAppleAuthSession {
  readonly requested: number[] = [];
  constructor(private readonly answers: Array<GGIDAppleCredential | null> = []) {}

  async requestCredential(): Promise<GGIDAppleCredential | null> {
    this.requested.push(1);
    const answer = this.answers.shift();
    if (answer === undefined) throw new Error('ScriptedAppleAuth has no answer left.');
    return answer;
  }
}

export function appleCredential(overrides: Partial<GGIDAppleCredential> = {}): GGIDAppleCredential {
  return {
    identityToken: 'apple-identity-token',
    authorizationCode: 'apple-auth-code',
    user: 'apple-user-001',
    fullName: { givenName: 'Ada', familyName: 'Lovelace' },
    email: 'ada@example.com',
    ...overrides,
  };
}

export interface Harness {
  client: GGIDClient;
  transport: FakeTransport;
  store: GGIDSessionStore & { value: GGIDSession | null };
  webAuth: ScriptedWebAuth;
  appleAuth: ScriptedAppleAuth;
  now: () => number;
}

export function makeHarness(options: { config?: GGIDConfig; answers?: WebAuthAnswer[]; apple?: Array<GGIDAppleCredential | null>; now?: number; deps?: Partial<GGIDClientDeps> } = {}): Harness {
  const transport = new FakeTransport();
  const store = createMemoryStore();
  const webAuth = new ScriptedWebAuth(options.answers ?? []);
  const appleAuth = new ScriptedAppleAuth(options.apple ?? []);
  let now = options.now ?? NOW;
  const client = new GGIDClient(options.config ?? CONFIG, {
    transport,
    store,
    webAuth,
    appleAuth,
    crypto: createNodeCrypto(),
    now: () => now,
    ...options.deps,
  });
  return { client, transport, store, webAuth, appleAuth, now: () => now };
}

export function tokenResponse(overrides: Partial<GGIDTokenResponse> = {}): GGIDTokenResponse {
  return {
    access_token: 'access-1',
    token_type: 'Bearer',
    expires_in: 900,
    refresh_token: 'refresh-1',
    id_token: makeIdToken({ nonce: undefined }),
    scope: 'openid profile email offline_access',
    ...overrides,
  };
}

export function makeIdToken(payload: Record<string, unknown>): string {
  const header = bytesToBase64url(utf8Encode(JSON.stringify({ alg: 'RS256', typ: 'JWT' })));
  const body = bytesToBase64url(utf8Encode(JSON.stringify(payload)));
  return `${header}.${body}.c2lnbmF0dXJl`;
}

/** A callback URL echoing the `state` of the authorize URL that was opened. */
export function callbackFor(authorizeUrl: string, code = 'the-code', extra: Record<string, string> = {}): string {
  const query = parseQuery(authorizeUrl);
  return `${REDIRECT_URI}?${encodeForm({ code, state: query.state ?? '', ...extra })}`;
}

export function storedSession(overrides: Partial<GGIDSession> = {}): GGIDSession {
  return {
    accessToken: 'stored-access',
    refreshToken: 'stored-refresh',
    idToken: makeIdToken({ sub: 'user-1', nonce: 'n1', exp: (NOW + 3_600_000) / 1000 }),
    expiresAt: NOW + 900_000,
    idTokenExpiresAt: NOW + 3_600_000,
    scope: 'openid profile email offline_access',
    clientId: CONFIG.clientId,
    tenantId: '332f0d75-66df-48c5-8bb7-a50dc04e3962',
    sub: 'user-1',
    ...overrides,
  };
}
