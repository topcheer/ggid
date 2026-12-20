import { GGIDError } from '../src/errors';
import { encodeForm, parseQuery } from '../src/form';
import { challengeFor, VERIFIER_PATTERN } from '../src/pkce';
import { parseAuthorizeResponse, parseTokenResponse } from '../src/client';
import { createNodeCrypto } from '../src/adapters/nodeCrypto';
import { DEFAULT_TENANT_ID, USER_AGENT } from '../src/types';
import {
  REDIRECT_URI,
  appleCredential,
  callbackFor,
  formOf,
  headersOf,
  jsonResponse,
  makeHarness,
  makeIdToken,
  redirectResponse,
  tokenResponse,
} from './helpers';

const TOKEN_URL = 'https://auth.ggid.dev/oauth/token';
const crypto = createNodeCrypto();

function expectCommonHeaders(req: { headers?: Record<string, string> }, bearer?: string): void {
  const headers = req.headers ?? {};
  expect(headers).toMatchObject({ 'X-Tenant-ID': DEFAULT_TENANT_ID, 'Accept-Language': 'en', 'User-Agent': USER_AGENT });
  if (bearer) expect(headers.Authorization).toBe(`Bearer ${bearer}`);
  else expect(headers.Authorization).toBeUndefined();
}

describe('hostedSignIn', () => {
  it('happy path: authorize URL params, state verified, token body exact, session persisted', async () => {
    const h = makeHarness({ answers: [(url) => callbackFor(url)] });
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => {
      const nonce = parseQuery(h.webAuth.opened[0].url).nonce;
      return jsonResponse(200, tokenResponse({ id_token: makeIdToken({ sub: 'user-1', nonce, exp: (h.now() + 3_600_000) / 1000 }) }));
    });

    const session = await h.client.hostedSignIn();

    // Browser session: one open, told the FULL registered redirect URI (Android matches by prefix).
    expect(h.webAuth.opened).toHaveLength(1);
    const opened = h.webAuth.opened[0];
    expect(opened.redirectUri).toBe(REDIRECT_URI);
    expect(opened.url.startsWith('https://auth.ggid.dev/oauth/authorize?')).toBe(true);
    const query = parseQuery(opened.url);
    expect(query).toMatchObject({
      response_type: 'code',
      client_id: 'client-123',
      redirect_uri: REDIRECT_URI,
      scope: 'openid profile email offline_access',
      code_challenge_method: 'S256',
    });
    expect(query.code_challenge).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(query.state).toMatch(/^[A-Za-z0-9_-]{32}$/);
    expect(query.nonce).toMatch(/^[A-Za-z0-9_-]{32}$/);
    expect(query.auth_ticket).toBeUndefined();

    // Token exchange: exact form body, bound to the challenge.
    expect(h.transport.count('/oauth/token')).toBe(1);
    const tokenReq = h.transport.callsTo('/oauth/token')[0];
    expect(tokenReq.method).toBe('POST');
    expect(tokenReq.url).toBe(TOKEN_URL);
    expect(headersOf(tokenReq)['Content-Type']).toBe('application/x-www-form-urlencoded');
    expectCommonHeaders(tokenReq);
    const form = formOf(tokenReq);
    expect(form).toEqual({
      grant_type: 'authorization_code',
      code: 'the-code',
      redirect_uri: REDIRECT_URI,
      client_id: 'client-123',
      code_verifier: expect.stringMatching(VERIFIER_PATTERN),
    });
    expect(challengeFor(crypto, form.code_verifier)).toBe(query.code_challenge);

    // Session persisted with every field the app needs.
    expect(session).toEqual({
      accessToken: 'access-1',
      refreshToken: 'refresh-1',
      idToken: expect.any(String),
      expiresAt: h.now() + 900_000,
      idTokenExpiresAt: h.now() + 3_600_000,
      scope: 'openid profile email offline_access',
      clientId: 'client-123',
      tenantId: DEFAULT_TENANT_ID,
      sub: 'user-1',
    });
    expect(h.store.value?.accessToken).toBe('access-1');
    await expect(h.client.currentSession()).resolves.toEqual(session);
    // Only one request in total beyond the token exchange.
    expect(h.transport.calls).toHaveLength(1);
  });

  it('cancelled (browser dismissed) resolves null and never calls the token endpoint', async () => {
    const h = makeHarness({ answers: [null] });
    await expect(h.client.hostedSignIn()).resolves.toBeNull();
    expect(h.transport.calls).toHaveLength(0);
    expect(h.store.value).toBeNull();
  });

  it('an access_denied callback is a cancellation (null)', async () => {
    const h = makeHarness({ answers: [`${REDIRECT_URI}?error=access_denied&error_description=User+refused`] });
    await expect(h.client.hostedSignIn()).resolves.toBeNull();
    expect(h.transport.calls).toHaveLength(0);
  });

  it('accepts the callback in every slash spelling iOS may produce, while the authorize URL sends the registered single-slash one', async () => {
    for (const spelling of ['gg.ai.chat:/oauth/callback', 'gg.ai.chat://oauth/callback', 'gg.ai.chat:///oauth/callback']) {
      const h = makeHarness({ answers: [(url) => `${spelling}?${encodeForm({ code: 'the-code', state: parseQuery(url).state ?? '' })}`] });
      h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));

      const session = await h.client.hostedSignIn();

      expect(parseQuery(h.webAuth.opened[0].url).redirect_uri).toBe('gg.ai.chat:/oauth/callback');
      expect(formOf(h.transport.callsTo('/oauth/token')[0])).toMatchObject({ grant_type: 'authorization_code', code: 'the-code', redirect_uri: 'gg.ai.chat:/oauth/callback' });
      expect(session?.accessToken).toBe('access-1');
    }
  });

  it('a token-style callback in a double-slash spelling is read from the fragment', async () => {
    const h = makeHarness({ answers: [(url) => `gg.ai.chat://oauth/callback#access_token=frag-at&expires_in=3600&state=${parseQuery(url).state}`] });
    await expect(h.client.hostedSignIn()).resolves.toMatchObject({ accessToken: 'frag-at', expiresAt: h.now() + 3_600_000 });
    expect(h.transport.calls).toHaveLength(0);
  });

  it('an error callback throws invalid_request with the server text', async () => {
    const h = makeHarness({ answers: [`${REDIRECT_URI}?error=server_error&error_description=boom`] });
    await expect(h.client.hostedSignIn()).rejects.toMatchObject({ code: 'invalid_request', message: 'server_error: boom' });
    expect(h.transport.calls).toHaveLength(0);
  });

  it('a callback with a state that is not ours throws invalid_state before any exchange', async () => {
    const h = makeHarness({ answers: [`${REDIRECT_URI}?code=the-code&state=forged`] });
    await expect(h.client.hostedSignIn()).rejects.toMatchObject({ code: 'invalid_state' });
    expect(h.transport.calls).toHaveLength(0);
    expect(h.store.value).toBeNull();
  });

  it('an ID token whose nonce differs throws invalid_nonce and stores nothing', async () => {
    const h = makeHarness({ answers: [(url) => callbackFor(url)] });
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse({ id_token: makeIdToken({ sub: 'user-1', nonce: 'other-nonce' }) })));
    await expect(h.client.hostedSignIn()).rejects.toMatchObject({ code: 'invalid_nonce' });
    expect(h.store.value).toBeNull();
  });

  it('an ID token without a nonce claim is accepted (Swift checks the echo only when present)', async () => {
    const h = makeHarness({ answers: [(url) => callbackFor(url)] });
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse({ id_token: makeIdToken({ sub: 'user-1' }) })));
    const session = await h.client.hostedSignIn();
    expect(session?.sub).toBe('user-1');
    expect(session?.idTokenExpiresAt).toBeUndefined();
  });

  it('a token endpoint refusal collapses to auth_ticket_rejected, invalid_client stays distinct', async () => {
    const h1 = makeHarness({ answers: [(url) => callbackFor(url)] });
    h1.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(400, { error: 'invalid_grant', error_description: 'code expired' }));
    await expect(h1.client.hostedSignIn()).rejects.toMatchObject({ code: 'auth_ticket_rejected', status: 400 });

    const h2 = makeHarness({ answers: [(url) => callbackFor(url)] });
    h2.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(401, { error: 'invalid_client' }));
    await expect(h2.client.hostedSignIn()).rejects.toMatchObject({ code: 'invalid_client', status: 401 });

    const h3 = makeHarness({ answers: [(url) => callbackFor(url)] });
    h3.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(503, { error: 'temporary' }));
    await expect(h3.client.hostedSignIn()).rejects.toMatchObject({ code: 'server_error', status: 503 });
  });

  it('completeSignIn without a pending attempt is invalid_request', async () => {
    const h = makeHarness();
    await expect(h.client.completeSignIn(`${REDIRECT_URI}?code=x&state=y`)).rejects.toMatchObject({ code: 'invalid_request' });
  });

  it('a callback carrying the tokens in the fragment becomes a session without an exchange', async () => {
    const h = makeHarness({ answers: [(url) => `${REDIRECT_URI}#access_token=frag-at&refresh_token=frag-rt&expires_in=3600&provider=google&state=${parseQuery(url).state}`] });
    const session = await h.client.signInWithConnector({ id: 'google', name: 'Google', provider: 'google' });
    expect(session).toMatchObject({ accessToken: 'frag-at', refreshToken: 'frag-rt', signInProvider: 'google', expiresAt: h.now() + 3_600_000 });
    expect(h.transport.calls).toHaveLength(0);
  });
});

describe('signInWithConnector', () => {
  it('starts at /api/v1/auth/social/{provider} with the Swift parameters and exchanges with provider on the session', async () => {
    const h = makeHarness({ answers: [(url) => callbackFor(url, 'social-code')] });
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));

    const session = await h.client.signInWithConnector({ id: 'google', name: 'Google', provider: 'google' });

    const opened = h.webAuth.opened[0];
    expect(opened.redirectUri).toBe(REDIRECT_URI);
    expect(opened.url.startsWith('https://auth.ggid.dev/api/v1/auth/social/google?')).toBe(true);
    const query = parseQuery(opened.url);
    expect(query).toMatchObject({
      redirect_uri: REDIRECT_URI,
      tenant_id: DEFAULT_TENANT_ID,
      client_id: 'client-123',
      code_challenge_method: 'S256',
      scope: 'openid profile email offline_access',
    });
    expect(query.state).toMatch(/^[A-Za-z0-9_-]{32}$/);
    expect(query.nonce).toMatch(/^[A-Za-z0-9_-]{32}$/);
    const form = formOf(h.transport.callsTo('/oauth/token')[0]);
    expect(form).toMatchObject({ grant_type: 'authorization_code', code: 'social-code', code_verifier: expect.stringMatching(VERIFIER_PATTERN) });
    expect(challengeFor(crypto, form.code_verifier)).toBe(query.code_challenge);
    expect(session?.signInProvider).toBe('google');
  });

  it('url-encodes the provider slug', async () => {
    const h = makeHarness({ answers: [null] });
    await expect(h.client.signInWithConnector({ id: 'x', name: 'X', provider: 'acme sso' })).resolves.toBeNull();
    expect(h.webAuth.opened[0].url).toContain('/api/v1/auth/social/acme%20sso?');
  });

  it('a provider error in the callback is social_sign_in_failed with the code as cause', async () => {
    const h = makeHarness({ answers: [`${REDIRECT_URI}?error=access_denied`] });
    await expect(h.client.signInWithConnector({ id: 'g', name: 'G', provider: 'google' })).resolves.toBeNull();
    const h2 = makeHarness({ answers: [`${REDIRECT_URI}?error=provider_down&error_description=nope`] });
    await expect(h2.client.signInWithConnector({ id: 'g', name: 'G', provider: 'google' })).rejects.toMatchObject({ code: 'invalid_request', message: 'provider_down: nope' });
  });
});

describe('socialConnectors', () => {
  it('GETs /api/v1/auth/social/connectors?client_id=... with the common headers and parses {connectors: [...]}', async () => {
    const h = makeHarness();
    h.transport.respondTo(
      { urlIncludes: '/api/v1/auth/social/connectors' },
      () =>
        jsonResponse(200, {
          connectors: [
            { id: 'apple', name: 'Apple', provider: 'apple', icon: 'apple.svg', native: true },
            { id: 'c-2', name: 'Acme Okta', provider: 'okta' },
          ],
        }),
    );
    const connectors = await h.client.socialConnectors();
    const req = h.transport.calls[0];
    expect(req.method).toBe('GET');
    expect(req.url).toBe('https://auth.ggid.dev/api/v1/auth/social/connectors?client_id=client-123');
    expectCommonHeaders(req);
    expect(connectors).toEqual([
      { id: 'apple', name: 'Apple', provider: 'apple', icon: 'apple.svg', native: true },
      { id: 'c-2', name: 'Acme Okta', provider: 'okta', icon: undefined, native: undefined },
    ]);
  });

  it('accepts a bare array and refuses anything else with decoding_error', async () => {
    const h = makeHarness();
    h.transport.respondTo({ urlIncludes: '/connectors' }, () => jsonResponse(200, [{ id: 'github', name: 'GitHub', provider: 'github' }]));
    expect(await h.client.socialConnectors()).toEqual([{ id: 'github', name: 'GitHub', provider: 'github', icon: undefined, native: undefined }]);
    h.transport.respondTo({ urlIncludes: '/connectors' }, () => jsonResponse(200, { connectors: 'nope' }));
    await expect(h.client.socialConnectors()).rejects.toMatchObject({ code: 'decoding_error' });
    h.transport.respondTo({ urlIncludes: '/connectors' }, () => jsonResponse(500, {}));
    await expect(h.client.socialConnectors()).rejects.toMatchObject({ code: 'server_error' });
  });
});

describe('signInWithApple', () => {
  function appleHarness(nativeAnswer: ReturnType<typeof jsonResponse> | ((req: { body?: unknown }) => ReturnType<typeof jsonResponse>), webAnswer: (url: string) => string, config: Record<string, unknown> = {}) {
    const h = makeHarness({ config: { clientId: 'client-123', redirectUri: REDIRECT_URI, ...config }, apple: [appleCredential()], answers: [webAnswer] });
    h.transport.respondTo({ urlIncludes: '/api/v1/auth/social/apple/native' }, nativeAnswer);
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => {
      const nonce = parseQuery(h.webAuth.opened[0].url).nonce;
      return jsonResponse(200, tokenResponse({ id_token: makeIdToken({ sub: 'apple-user', nonce }) }));
    });
    return h;
  }

  it('posts the sheet code with the attempt values, follows the redirect in the browser, exchanges with provider apple', async () => {
    const h = appleHarness(
      (req) => {
        const body = JSON.parse(req.body as string) as { state: string };
        return jsonResponse(200, { redirect: `/oauth/authorize?auth_ticket=ticket-1&state=${body.state}` });
      },
      (url) => callbackFor(url, 'apple-code'),
    );

    const session = await h.client.signInWithApple();

    // Native body, exactly as AppleNativeSignIn.appleNativeFinish builds it.
    const nativeReq = h.transport.callsTo('/api/v1/auth/social/apple/native')[0];
    expect(nativeReq.method).toBe('POST');
    expect(headersOf(nativeReq)['Content-Type']).toBe('application/json');
    expectCommonHeaders(nativeReq);
    const body = JSON.parse(nativeReq.body as string) as Record<string, unknown>;
    expect(body).toEqual({
      code: 'apple-auth-code',
      client_id: 'client-123',
      redirect_uri: REDIRECT_URI,
      code_challenge: expect.stringMatching(/^[A-Za-z0-9_-]{43}$/),
      code_challenge_method: 'S256',
      state: expect.stringMatching(/^[A-Za-z0-9_-]{32}$/),
      nonce: expect.stringMatching(/^[A-Za-z0-9_-]{32}$/),
      user: { first_name: 'Ada', last_name: 'Lovelace' },
      scope: 'openid profile email offline_access',
    });

    // The redirect is opened in the browser session, resolved against the issuer.
    expect(h.webAuth.opened).toHaveLength(1);
    expect(h.webAuth.opened[0].url).toBe(`https://auth.ggid.dev/oauth/authorize?auth_ticket=ticket-1&state=${body.state as string}`);
    expect(h.webAuth.opened[0].redirectUri).toBe(REDIRECT_URI);

    // Exchange bound to the attempt: verifier hashes to the posted challenge, nonce echoed.
    const form = formOf(h.transport.callsTo('/oauth/token')[0]);
    expect(form).toMatchObject({ grant_type: 'authorization_code', code: 'apple-code', redirect_uri: REDIRECT_URI, client_id: 'client-123' });
    expect(challengeFor(crypto, form.code_verifier)).toBe(body.code_challenge);
    expect(session).toMatchObject({ accessToken: 'access-1', signInProvider: 'apple', sub: 'apple-user' });
    expect(h.appleAuth.requested).toHaveLength(1);
  });

  it('leaves the user object out when the sheet gave no name', async () => {
    const h = makeHarness({ apple: [appleCredential({ fullName: undefined })], answers: [(url) => callbackFor(url)] });
    h.transport.respondTo({ urlIncludes: '/apple/native' }, (req) => jsonResponse(200, { redirect: `/oauth/authorize?state=${(JSON.parse(req.body as string) as { state: string }).state}` }));
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));
    await h.client.signInWithApple();
    expect(JSON.parse(h.transport.callsTo('/apple/native')[0].body as string)).not.toHaveProperty('user');
  });

  it('with accountChoice: "create" the account is created without asking: account_choice → provision {state, action: create} → redirect → exchange', async () => {
    let attemptState = '';
    const h = appleHarness(
      (req) => {
        attemptState = (JSON.parse(req.body as string) as { state: string }).state;
        return jsonResponse(200, { account_choice: { state: 'choice-1', email: 'ada@example.com', name: 'Ada Lovelace', expires_in: 300 } });
      },
      (url) => callbackFor(url, 'apple-code'),
      { accountChoice: 'create' },
    );
    h.transport.respondTo({ urlIncludes: '/api/v1/auth/social/provision' }, () =>
      jsonResponse(200, { redirect: `/oauth/authorize?auth_ticket=ticket-2&state=${attemptState}` }),
    );

    const session = await h.client.signInWithApple();

    // AppleNativeSignIn.resolveAccountChoice(.create): the body is exactly {state, action}.
    const provision = h.transport.callsTo('/api/v1/auth/social/provision');
    expect(provision).toHaveLength(1);
    expect(provision[0].method).toBe('POST');
    expect(headersOf(provision[0])['Content-Type']).toBe('application/json');
    expectCommonHeaders(provision[0]);
    expect(JSON.parse(provision[0].body as string)).toEqual({ state: 'choice-1', action: 'create' });

    // The service's redirect is followed in the browser session and ends in a code exchange bound to the attempt.
    expect(h.webAuth.opened).toHaveLength(1);
    expect(h.webAuth.opened[0].url).toBe(`https://auth.ggid.dev/oauth/authorize?auth_ticket=ticket-2&state=${attemptState}`);
    const form = formOf(h.transport.callsTo('/oauth/token')[0]);
    expect(form).toMatchObject({ grant_type: 'authorization_code', code: 'apple-code', redirect_uri: REDIRECT_URI, client_id: 'client-123' });
    expect(session).toMatchObject({ accessToken: 'access-1', signInProvider: 'apple', sub: 'apple-user' });
  });

  it('by default (accountChoice: "prompt") a new Apple Account is NOT created: account_choice_required carries accountChoice, and resolveAccountChoice finishes it', async () => {
    let attemptState = '';
    const h = makeHarness({
      apple: [appleCredential()],
      answers: [(url) => callbackFor(url, 'apple-code')],
    });
    h.transport.respondTo({ urlIncludes: '/apple/native' }, (req) => {
      attemptState = (JSON.parse(req.body as string) as { state: string }).state;
      return jsonResponse(200, { account_choice: { state: 'choice-9', email: 'ada@example.com', name: 'Ada Lovelace', expires_in: 300 } });
    });
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));

    let caught: unknown;
    try {
      await h.client.signInWithApple();
    } catch (error) {
      caught = error;
    }
    expect(caught).toBeInstanceOf(GGIDError);
    const error = caught as GGIDError;
    expect(error.code).toBe('account_choice_required');
    expect(error.status).toBe(200);
    // The pending choice is on the error itself - and on cause, as before.
    expect(error.accountChoice).toMatchObject({ state: 'choice-9', email: 'ada@example.com', name: 'Ada Lovelace', expiresIn: 300 });
    expect(error.accountChoice?.attempt?.state).toBe(attemptState);
    expect(error.cause).toBe(error.accountChoice);
    expect(h.transport.callsTo('/auth/social/provision')).toHaveLength(0);

    h.transport.respondTo({ urlIncludes: '/auth/social/provision' }, () =>
      jsonResponse(200, { redirect: `/oauth/authorize?auth_ticket=ticket-3&state=${attemptState}` }),
    );
    const session = await h.client.resolveAccountChoice(error.accountChoice as never, { action: 'create' });
    expect(JSON.parse(h.transport.callsTo('/auth/social/provision')[0].body as string)).toEqual({ state: 'choice-9', action: 'create' });
    expect(session).toMatchObject({ accessToken: 'access-1', signInProvider: 'apple' });
  });

  it('automaticallyApproveConsent (true by default) no longer settles the account choice: consent and account choice are separate switches', async () => {
    const h = makeHarness({
      config: { clientId: 'client-123', redirectUri: REDIRECT_URI, automaticallyApproveConsent: true },
      apple: [appleCredential()],
      answers: [],
    });
    h.transport.respondTo({ urlIncludes: '/apple/native' }, () => jsonResponse(200, { account_choice: { state: 'choice-c', expires_in: 300 } }));
    await expect(h.client.signInWithApple()).rejects.toMatchObject({ code: 'account_choice_required', accountChoice: { state: 'choice-c' } });
    expect(h.transport.callsTo('/auth/social/provision')).toHaveLength(0);
  });

  it('falls back to the browser flow of the apple connector when the service has no native sign-in', async () => {
    const h = makeHarness({ apple: [appleCredential()], answers: [(url) => callbackFor(url)] });
    h.transport.respondTo({ urlIncludes: '/apple/native' }, () => jsonResponse(404, { error: 'not found' }));
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));

    const session = await h.client.signInWithApple();

    expect(h.transport.count('/apple/native')).toBe(1);
    expect(h.webAuth.opened[0].url.startsWith('https://auth.ggid.dev/api/v1/auth/social/apple?')).toBe(true);
    expect(session?.signInProvider).toBe('apple');
    expect(h.transport.count('/oauth/token')).toBe(1);
  });

  it('falls back as well on 403 native_not_enabled and on the "no native sign-in" 400', async () => {
    for (const answer of [() => jsonResponse(403, { error_code: 'native_not_enabled' }), () => jsonResponse(400, { error_code: 'invalid_request', error: 'This client has no native sign-in' })]) {
      const h = makeHarness({ apple: [appleCredential()], answers: [null] });
      h.transport.respondTo({ urlIncludes: '/apple/native' }, answer);
      await expect(h.client.signInWithApple()).resolves.toBeNull();
      expect(h.webAuth.opened[0].url).toContain('/api/v1/auth/social/apple?');
    }
  });

  it('a refused code is social_sign_in_failed and does not fall back', async () => {
    const h = makeHarness({ apple: [appleCredential()], answers: [] });
    h.transport.respondTo({ urlIncludes: '/apple/native' }, () => jsonResponse(400, { error: 'code used', error_code: 'invalid_code' }));
    await expect(h.client.signInWithApple()).rejects.toMatchObject({ code: 'social_sign_in_failed', cause: 'invalid_code' });
    expect(h.webAuth.opened).toHaveLength(0);
  });

  it('an account choice surfaces as account_choice_required with the pending state (and its attempt) under the default accountChoice', async () => {
    const h = makeHarness({ apple: [appleCredential()], answers: [] });
    h.transport.respondTo({ urlIncludes: '/apple/native' }, () =>
      jsonResponse(200, { account_choice: { state: 'choice-1', email: 'ada@example.com', name: 'Ada Lovelace', expires_in: 600 } }),
    );
    const error = (await h.client.signInWithApple().then(
      () => null,
      (e: unknown) => e,
    )) as GGIDError | null;
    expect(error).toBeInstanceOf(GGIDError);
    expect(error?.code).toBe('account_choice_required');
    expect(error?.accountChoice).toMatchObject({ state: 'choice-1', email: 'ada@example.com', name: 'Ada Lovelace', expiresIn: 600 });
    expect((error?.accountChoice as { attempt?: { state: string } }).attempt?.state).toMatch(/^[A-Za-z0-9_-]{32}$/);
    expect(h.transport.callsTo('/auth/social/provision')).toHaveLength(0);
  });

  it('a dismissed sheet resolves null without any request', async () => {
    const h = makeHarness({ apple: [null], answers: [] });
    await expect(h.client.signInWithApple()).resolves.toBeNull();
    expect(h.transport.calls).toHaveLength(0);
  });

  it('a sheet answer without an authorization code is apple_sign_in_unavailable', async () => {
    const h = makeHarness({ apple: [appleCredential({ authorizationCode: undefined })], answers: [] });
    await expect(h.client.signInWithApple()).rejects.toMatchObject({ code: 'apple_sign_in_unavailable' });
  });
});

describe('parseAuthorizeResponse / parseTokenResponse (shared parsing)', () => {
  it('reads the code from a 3xx Location with form decoding', () => {
    const outcome = parseAuthorizeResponse(redirectResponse(`${REDIRECT_URI}?code=a+b%2Fc&state=s1`), { fallbackState: 'fb', issuer: 'https://auth.ggid.dev', defaultScopes: ['openid'] });
    expect(outcome).toEqual({ kind: 'code', code: 'a b/c', state: 's1' });
  });

  it('reads the code from a 3xx Location in any slash spelling of the callback', () => {
    const ctx = { fallbackState: 'fb', issuer: 'https://auth.ggid.dev', defaultScopes: ['openid'] };
    for (const spelling of ['gg.ai.chat:/oauth/callback', 'gg.ai.chat://oauth/callback', 'gg.ai.chat:///oauth/callback']) {
      expect(parseAuthorizeResponse(redirectResponse(`${spelling}?code=c1&state=s9`), ctx)).toEqual({ kind: 'code', code: 'c1', state: 's9' });
      expect(() => parseAuthorizeResponse(redirectResponse(`${spelling}?error=access_denied`), ctx)).toThrow(expect.objectContaining({ code: 'invalid_request' }));
    }
  });

  it('reads consent_required, resolves the consent URL against the issuer and falls back to the state', () => {
    const outcome = parseAuthorizeResponse(jsonResponse(200, { status: 'consent_required', consent_url: '/oauth/consent?c=1', client_id: 'client-123', client_name: 'Chat', requested_scopes: ['openid', 'custom:read'] }), {
      fallbackState: 'fb-state',
      issuer: 'https://auth.ggid.dev',
      defaultScopes: ['openid'],
    });
    expect(outcome).toEqual({
      kind: 'consent',
      consent: { consentUrl: 'https://auth.ggid.dev/oauth/consent?c=1', clientId: 'client-123', clientName: 'Chat', requestedScopes: ['openid', 'custom:read'], state: 'fb-state' },
    });
  });

  it('a 200 without JSON is the hosted page: ticket_rejected', () => {
    const outcome = parseAuthorizeResponse({ status: 200, headers: { 'Content-Type': 'text/html' }, body: '<html>Login</html>' }, { fallbackState: 's', issuer: 'https://auth.ggid.dev', defaultScopes: [] });
    expect(outcome).toEqual({ kind: 'ticket_rejected' });
  });

  it('invalid_request about redirect_uri is invalid_configuration; other errors stay invalid_request', () => {
    const ctx = { fallbackState: 's', issuer: 'https://auth.ggid.dev', defaultScopes: [] };
    expect(() => parseAuthorizeResponse(jsonResponse(400, { error: 'invalid_request', error_description: 'redirect_uri not registered' }), ctx)).toThrow(expect.objectContaining({ code: 'invalid_configuration' }));
    expect(() => parseAuthorizeResponse(jsonResponse(400, { error: 'invalid_request', error_description: 'bad prompt' }), ctx)).toThrow(expect.objectContaining({ code: 'invalid_request' }));
    expect(() => parseAuthorizeResponse(jsonResponse(400, { error: 'unauthorized_client' }), ctx)).toThrow(expect.objectContaining({ code: 'invalid_client' }));
  });

  it('reads expires_in as a number or a numeric string and needs an access_token', () => {
    expect(parseTokenResponse(JSON.stringify({ access_token: 'a', expires_in: '900', refresh_token: 'r', id_token: 'i', scope: 'openid', token_type: 'Bearer' }))).toEqual({
      access_token: 'a',
      token_type: 'Bearer',
      expires_in: '900',
      refresh_token: 'r',
      id_token: 'i',
      scope: 'openid',
    });
    expect(parseTokenResponse(JSON.stringify({ access_token: 'a', expires_in: 15 }))).toEqual({ access_token: 'a', expires_in: 15 });
    expect(parseTokenResponse(JSON.stringify({ expires_in: 15 }))).toBeNull();
    expect(parseTokenResponse('not json')).toBeNull();
  });
});
