import { GGIDError } from '../src/errors';
import { DEFAULT_TENANT_ID, GGIDSession, USER_AGENT } from '../src/types';
import { NOW, appleCredential, formOf, headersOf, jsonResponse, makeHarness, makeIdToken, storedSession, tokenResponse } from './helpers';

const TOKEN = '/oauth/token';
const REVOKE = '/oauth/revoke';

async function rejectCode(promise: Promise<unknown>): Promise<GGIDError> {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  );
  expect(error).toBeInstanceOf(GGIDError);
  return error as GGIDError;
}

async function signedIn(overrides: Partial<GGIDSession> = {}): Promise<ReturnType<typeof makeHarness>> {
  const h = makeHarness();
  await h.store.save(storedSession(overrides));
  return h;
}

describe('validSession / refresh', () => {
  it('returns the stored session untouched while access and ID tokens are far from expiry', async () => {
    const h = await signedIn();
    await expect(h.client.validSession()).resolves.toEqual(storedSession());
    await expect(h.client.getAccessToken()).resolves.toBe('stored-access');
    await expect(h.client.getIdToken()).resolves.toBe(storedSession().idToken);
    expect(h.transport.calls).toHaveLength(0);
  });

  it('refreshes inside the 60 s skew window with grant_type=refresh_token, the granted scopes and the client id', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000, scope: 'openid profile email custom:read' });
    h.transport.respondTo({ urlIncludes: TOKEN }, (req) => {
      expect(h.transport.count(TOKEN)).toBe(1);
      return jsonResponse(200, tokenResponse({ access_token: 'new-access', refresh_token: 'rotated', expires_in: 900 }));
    });

    const session = await h.client.validSession();

    expect(h.transport.count(TOKEN)).toBe(1);
    const req = h.transport.callsTo(TOKEN)[0];
    expect(req.method).toBe('POST');
    expect(req.url).toBe('https://auth.ggid.dev/oauth/token');
    expect(headersOf(req)).toMatchObject({
      'Content-Type': 'application/x-www-form-urlencoded',
      'X-Tenant-ID': DEFAULT_TENANT_ID,
      'Accept-Language': 'en',
      'User-Agent': USER_AGENT,
    });
    expect(headersOf(req).Authorization).toBeUndefined();
    expect(formOf(req)).toEqual({
      grant_type: 'refresh_token',
      refresh_token: 'stored-refresh',
      client_id: 'client-123',
      scope: 'openid profile email custom:read',
    });
    expect(session).toMatchObject({ accessToken: 'new-access', refreshToken: 'rotated', expiresAt: NOW + 900_000 });
    expect(h.store.value?.refreshToken).toBe('rotated');
  });

  it('refreshes when only the ID token is inside the skew window', async () => {
    const h = await signedIn({ idTokenExpiresAt: NOW + 10_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse()));
    await h.client.validSession();
    expect(h.transport.count(TOKEN)).toBe(1);
  });

  it('refresh(force) rotates even when the session is still valid', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse({ access_token: 'forced' })));
    await expect(h.client.refresh()).resolves.toMatchObject({ accessToken: 'forced' });
    expect(h.transport.count(TOKEN)).toBe(1);
  });

  it('invalid_grant (400) is session_expired: the stored session is cleared', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(400, { error: 'invalid_grant', error_description: 'refresh token reused' }));
    const error = await rejectCode(h.client.validSession());
    expect(error.code).toBe('session_expired');
    expect(error.status).toBe(400);
    expect((error.cause as GGIDError).code).toBe('invalid_grant');
    expect(h.store.value).toBeNull();
  });

  it('a 401 on refresh is session_expired and clears the session too', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(401, { error: 'invalid_token' }));
    const error = await rejectCode(h.client.refresh());
    expect(error.code).toBe('session_expired');
    expect(h.store.value).toBeNull();
  });

  it('invalid_client is reported as such, before the 400 rule, and keeps the session', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(400, { error: 'invalid_client' }));
    expect((await rejectCode(h.client.refresh())).code).toBe('invalid_client');
    expect(h.store.value).not.toBeNull();
  });

  it('429 is rate_limited with Retry-After, and 5xx is server_error; neither clears the session', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(429, { error: 'rate_limited' }, { 'Retry-After': '30' }));
    const limited = await rejectCode(h.client.refresh());
    expect(limited).toMatchObject({ code: 'rate_limited', status: 429, retryAfterSeconds: 30 });
    expect(h.store.value).not.toBeNull();

    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(503, { error: 'unavailable', request_id: 'req-7' }));
    expect(await rejectCode(h.client.refresh())).toMatchObject({ code: 'server_error', status: 503, requestId: 'req-7' });
    expect(h.store.value).not.toBeNull();
  });

  it('a transport failure is network_error and leaves the session alone', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.failWith({ urlIncludes: TOKEN }, new Error('socket hang up'));
    const error = await rejectCode(h.client.refresh());
    expect(error.code).toBe('network_error');
    expect(error.message).toBe('socket hang up');
    expect(h.store.value).not.toBeNull();
  });

  it('a 200 without a token is decoding_error', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, { token_type: 'Bearer' }));
    expect((await rejectCode(h.client.refresh())).code).toBe('decoding_error');
  });

  it('a session without a refresh token is returned while valid, and ends when expired', async () => {
    const h = await signedIn({ refreshToken: undefined });
    await expect(h.client.validSession()).resolves.toMatchObject({ accessToken: 'stored-access' });
    expect(h.transport.calls).toHaveLength(0);

    await h.store.save(storedSession({ refreshToken: undefined, expiresAt: NOW - 1 }));
    expect((await rejectCode(h.client.validSession())).code).toBe('session_expired');
    expect(h.store.value).toBeNull();
    expect(h.transport.calls).toHaveLength(0);
  });

  it('no session, or one of another client or tenant, is session_expired', async () => {
    const h = makeHarness();
    expect((await rejectCode(h.client.validSession())).code).toBe('session_expired');
    await h.store.save(storedSession({ clientId: 'someone-else' }));
    await expect(h.client.currentSession()).resolves.toBeNull();
    await h.store.save(storedSession({ tenantId: 'tenant-9' }));
    await expect(h.client.restore()).resolves.toBeNull();
    expect((await rejectCode(h.client.validSession())).code).toBe('session_expired');
  });

  it('getIdToken without an ID token is invalid_request', async () => {
    const h = await signedIn({ idToken: undefined, idTokenExpiresAt: undefined });
    expect((await rejectCode(h.client.getIdToken())).code).toBe('invalid_request');
  });

  it('restore keeps a session that has a refresh token even when the access token expired', async () => {
    const h = await signedIn({ expiresAt: NOW - 1 });
    await expect(h.client.restore()).resolves.toMatchObject({ accessToken: 'stored-access' });
  });
});

describe('single-flight refresh', () => {
  it('ten concurrent validSession() callers share one token request and the new session', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    let served = 0;
    h.transport.respondTo({ urlIncludes: TOKEN }, async () => {
      served += 1;
      await Promise.resolve();
      return jsonResponse(200, tokenResponse({ access_token: `access-${served}`, refresh_token: `refresh-${served}` }));
    });

    const sessions = await Promise.all(Array.from({ length: 10 }, () => h.client.validSession()));

    expect(h.transport.count(TOKEN)).toBe(1);
    expect(sessions.every((s) => s.accessToken === 'access-1')).toBe(true);
    expect(h.store.value?.refreshToken).toBe('refresh-1');
  });

  it('a refresh that fails session_expired fails every waiter and clears once', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(400, { error: 'invalid_grant' }));
    const results = await Promise.allSettled(Array.from({ length: 5 }, () => h.client.validSession()));
    expect(results.every((r) => r.status === 'rejected')).toBe(true);
    expect(h.transport.count(TOKEN)).toBe(1);
    expect(h.store.value).toBeNull();
  });
});

describe('refresh carry-over (makeSession(token, replacing:))', () => {
  it('keeps refresh token, ID token, its expiry, scope, provider and sub when the answer omits them', async () => {
    const previous = storedSession({ signInProvider: 'apple' });
    const h = await signedIn(previous);
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, { access_token: 'new-access', expires_in: 300 }));

    const session = await h.client.refresh();

    expect(session).toEqual({
      accessToken: 'new-access',
      expiresAt: NOW + 300_000,
      refreshToken: 'stored-refresh',
      idToken: previous.idToken,
      idTokenExpiresAt: previous.idTokenExpiresAt,
      scope: previous.scope,
      clientId: 'client-123',
      tenantId: DEFAULT_TENANT_ID,
      signInProvider: 'apple',
      sub: 'user-1',
    });
    expect(h.store.value).toEqual(session);
  });

  it('a new ID token replaces the old claims, and the scope falls back to the configured scopes', async () => {
    const h = await signedIn({ scope: undefined });
    const idToken = makeIdToken({ sub: 'user-2', exp: (NOW + 7_200_000) / 1000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, { access_token: 'a', expires_in: 60, id_token: idToken }));
    const session = await h.client.refresh();
    expect(session).toMatchObject({ idToken, sub: 'user-2', idTokenExpiresAt: NOW + 7_200_000, scope: 'openid profile email offline_access' });
  });

  it('expires_in is read as a numeric string and clamped at 0', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, { access_token: 'a', expires_in: '120' }));
    await expect(h.client.refresh()).resolves.toMatchObject({ expiresAt: NOW + 120_000 });
    await h.store.save(storedSession());
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, { access_token: 'b', expires_in: -5 }));
    await expect(h.client.refresh()).resolves.toMatchObject({ expiresAt: NOW });
  });
});

describe('signOut', () => {
  it('revokes the refresh token first, then the access token, and always clears the stored session', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));

    const report = await h.client.signOut();

    expect(report).toEqual({ accessTokenRevoked: true, refreshTokenRevoked: true });
    const revokes = h.transport.callsTo(REVOKE);
    expect(revokes).toHaveLength(2);
    expect(revokes.map((r) => r.url)).toEqual(['https://auth.ggid.dev/oauth/revoke', 'https://auth.ggid.dev/oauth/revoke']);
    expect(revokes.map((r) => headersOf(r)['Content-Type'])).toEqual(['application/x-www-form-urlencoded', 'application/x-www-form-urlencoded']);
    expect(formOf(revokes[0])).toEqual({ token: 'stored-refresh', token_type_hint: 'refresh_token', client_id: 'client-123' });
    expect(formOf(revokes[1])).toEqual({ token: 'stored-access', token_type_hint: 'access_token', client_id: 'client-123' });
    expect(headersOf(revokes[0])).toMatchObject({ 'X-Tenant-ID': DEFAULT_TENANT_ID, 'User-Agent': USER_AGENT });
    expect(h.store.value).toBeNull();
    expect(h.transport.calls).toHaveLength(2);
  });

  it('never throws: a transport failure reports false and still clears', async () => {
    const h = await signedIn();
    h.transport.failWith({ urlIncludes: REVOKE }, new Error('offline'));
    await expect(h.client.signOut()).resolves.toEqual({ accessTokenRevoked: false, refreshTokenRevoked: false });
    expect(h.store.value).toBeNull();
  });

  it('a 400 on revoke means the token was already ineffective; 429 propagates as false', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: REVOKE }, (req) => (formOf(req).token_type_hint === 'refresh_token' ? jsonResponse(400, { error: 'invalid_grant' }) : jsonResponse(200, {})));
    await expect(h.client.signOut()).resolves.toEqual({ accessTokenRevoked: true, refreshTokenRevoked: false });

    await h.store.save(storedSession());
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(429, {}, { 'Retry-After': '9' }));
    await expect(h.client.signOut()).resolves.toEqual({ accessTokenRevoked: false, refreshTokenRevoked: false });
    expect(h.store.value).toBeNull();
  });

  it('without a session nothing is sent', async () => {
    const h = makeHarness();
    await expect(h.client.signOut()).resolves.toEqual({ accessTokenRevoked: false, refreshTokenRevoked: false });
    expect(h.transport.calls).toHaveLength(0);
  });

  it('clearSession forgets the session without a request', async () => {
    const h = await signedIn();
    await h.client.clearSession();
    expect(h.store.value).toBeNull();
    expect(h.transport.calls).toHaveLength(0);
  });
});

describe('userProfile', () => {
  const USERINFO = '/api/v1/oauth/userinfo';
  const AUTH_ME = '/api/v1/auth/me';

  it('GETs /api/v1/oauth/userinfo with the access token as Bearer and maps the profile', async () => {
    const h = await signedIn();
    h.transport.respondTo(
      { urlIncludes: USERINFO },
      () => jsonResponse(200, { sub: 'user-1', preferred_username: 'ada', name: 'Ada Lovelace', email: 'ada@example.com', email_verified: true, roles: ['admin'], permissions: ['read:all'], picture: 'https://p.example/ada.png' }),
    );

    const profile = await h.client.userProfile();

    const req = h.transport.calls[0];
    expect(req.method).toBe('GET');
    expect(req.url).toBe(`https://auth.ggid.dev${USERINFO}`);
    expect(headersOf(req)).toMatchObject({ Authorization: 'Bearer stored-access', 'X-Tenant-ID': DEFAULT_TENANT_ID, 'User-Agent': USER_AGENT });
    expect(profile).toEqual({ sub: 'user-1', username: 'ada', name: 'Ada Lovelace', email: 'ada@example.com', emailVerified: true, roles: ['admin'], permissions: ['read:all'], picture: 'https://p.example/ada.png' });
  });

  it('refreshes first when the access token is inside the skew window', async () => {
    const h = await signedIn({ expiresAt: NOW + 30_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse({ access_token: 'fresh-access' })));
    h.transport.respondTo({ urlIncludes: USERINFO }, (req) => jsonResponse(200, { sub: headersOf(req).Authorization === 'Bearer fresh-access' ? 'user-1' : 'wrong' }));
    await expect(h.client.userProfile()).resolves.toMatchObject({ sub: 'user-1' });
  });

  it('falls back to /api/v1/auth/me for a social session the userinfo endpoint refuses', async () => {
    const h = await signedIn({ signInProvider: 'apple' });
    h.transport.respondTo({ urlIncludes: USERINFO }, () => jsonResponse(401, { error: 'invalid_token' }));
    h.transport.respondTo({ urlIncludes: AUTH_ME }, () => jsonResponse(200, { user_id: 'user-1', username: 'ada', email: 'ada@example.com', tenant_id: DEFAULT_TENANT_ID, roles: ['dev'] }));

    const profile = await h.client.userProfile();

    expect(h.transport.calls.map((c) => c.url)).toEqual([`https://auth.ggid.dev${USERINFO}`, `https://auth.ggid.dev${AUTH_ME}`]);
    expect(headersOf(h.transport.calls[1])).toMatchObject({ Authorization: 'Bearer stored-access' });
    expect(profile).toEqual({ sub: 'user-1', username: 'ada', email: 'ada@example.com', roles: ['dev'] });
    expect(h.store.value).not.toBeNull();
  });

  it('falls back as well when userinfo answers 200 without a sub for a social session', async () => {
    const h = await signedIn({ signInProvider: 'google' });
    h.transport.respondTo({ urlIncludes: USERINFO }, () => jsonResponse(200, { message: 'not a profile' }));
    h.transport.respondTo({ urlIncludes: AUTH_ME }, () => jsonResponse(200, { id: 'user-9', name: 'Nin' }));
    await expect(h.client.userProfile()).resolves.toEqual({ sub: 'user-9', name: 'Nin' });
  });

  it('a 401 for a non-social session is session_expired and clears the session', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: USERINFO }, () => jsonResponse(401, { error: 'invalid_token' }));
    expect((await rejectCode(h.client.userProfile())).code).toBe('session_expired');
    expect(h.store.value).toBeNull();
    expect(h.transport.count(AUTH_ME)).toBe(0);
  });

  it('a 403 without a social session is decoding_error with the status; 429 is rate_limited', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: USERINFO }, () => jsonResponse(403, { error: 'forbidden' }));
    expect(await rejectCode(h.client.userProfile())).toMatchObject({ code: 'decoding_error', status: 403 });
    h.transport.respondTo({ urlIncludes: USERINFO }, () => jsonResponse(429, {}, { 'Retry-After': '12' }));
    expect(await rejectCode(h.client.userProfile())).toMatchObject({ code: 'rate_limited', retryAfterSeconds: 12 });
  });
});

describe('deleteAccount', () => {
  const DELETE = '/api/v1/auth/account/delete';

  it('posts {confirm: "DELETE", password} with the Bearer token and clears the session', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(200, { deleted: true }));

    await h.client.deleteAccount({ password: 'correct horse' });

    const req = h.transport.callsTo(DELETE)[0];
    expect(req.method).toBe('POST');
    expect(req.url).toBe(`https://auth.ggid.dev${DELETE}`);
    expect(headersOf(req)).toMatchObject({ 'Content-Type': 'application/json', Authorization: 'Bearer stored-access', 'X-Tenant-ID': DEFAULT_TENANT_ID, 'User-Agent': USER_AGENT });
    expect(JSON.parse(req.body as string)).toEqual({ confirm: 'DELETE', password: 'correct horse' });
    expect(h.store.value).toBeNull();
  });

  it('posts {confirm: "DELETE", apple_code, client_id} for an Apple proof', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(200, {}));
    await h.client.deleteAccount({ appleCode: 'fresh-apple-code' });
    expect(JSON.parse(h.transport.callsTo(DELETE)[0].body as string)).toEqual({ confirm: 'DELETE', apple_code: 'fresh-apple-code', client_id: 'client-123' });
    expect(h.store.value).toBeNull();
  });

  it('without a proof shows the Apple sheet once more', async () => {
    const h = makeHarness({ apple: [appleCredential()] });
    await h.store.save(storedSession());
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(200, {}));
    await h.client.deleteAccount();
    expect(h.appleAuth.requested).toHaveLength(1);
    expect(JSON.parse(h.transport.callsTo(DELETE)[0].body as string)).toEqual({ confirm: 'DELETE', apple_code: 'apple-auth-code', client_id: 'client-123' });
  });

  it('a dismissed sheet is social_sign_in_cancelled and sends nothing', async () => {
    const h = makeHarness({ apple: [null] });
    await h.store.save(storedSession());
    expect((await rejectCode(h.client.deleteAccount())).code).toBe('social_sign_in_cancelled');
    expect(h.transport.calls).toHaveLength(0);
  });

  it('a 401 without an error_code is session_expired and clears the session', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(401, { error: 'token expired' }));
    expect((await rejectCode(h.client.deleteAccount({ password: 'x' }))).code).toBe('session_expired');
    expect(h.store.value).toBeNull();
  });

  it('maps the stable error codes', async () => {
    const h = await signedIn();
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(400, { error: 'no password', error_code: 'password_not_set' }));
    expect((await rejectCode(h.client.deleteAccount({ password: 'x' }))).code).toBe('password_not_set');
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(400, { error: 'wrong', error_code: 'password_verification_failed' }));
    expect((await rejectCode(h.client.deleteAccount({ password: 'x' }))).code).toBe('invalid_credentials');
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(400, { error: 'not yours', error_code: 'apple_verification_failed' }));
    expect(await rejectCode(h.client.deleteAccount({ appleCode: 'c' }))).toMatchObject({ code: 'social_sign_in_failed', cause: 'apple_verification_failed' });
    h.transport.respondTo({ urlIncludes: DELETE }, () => jsonResponse(403, { error: 'reauth', error_code: 'reauth_required' }));
    expect((await rejectCode(h.client.deleteAccount({ password: 'x' }))).code).toBe('reauthentication_required');
  });

  it('refreshes the session first when needed', async () => {
    const h = await signedIn({ expiresAt: NOW + 10_000 });
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse({ access_token: 'fresh-access' })));
    h.transport.respondTo({ urlIncludes: DELETE }, (req) => jsonResponse(200, { used: headersOf(req).Authorization }));
    await h.client.deleteAccount({ password: 'x' });
    expect(h.transport.callsTo(DELETE)[0].headers?.Authorization).toBe('Bearer fresh-access');
  });
});

describe('headers on every request', () => {
  it('carries X-Tenant-ID, Accept-Language and User-Agent configured on the client, plus Authorization when given', async () => {
    const h = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', tenantId: 'tenant-77', locale: 'zh-CN' } });
    await h.store.save(storedSession({ tenantId: 'tenant-77' }));
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse()));
    h.transport.respondTo({ urlIncludes: '/userinfo' }, () => jsonResponse(200, { sub: 'user-1' }));
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));
    await h.client.refresh();
    await h.client.userProfile();
    await h.client.signOut();

    expect(h.transport.calls).toHaveLength(4);
    for (const req of h.transport.calls) {
      expect(headersOf(req)).toMatchObject({ 'X-Tenant-ID': 'tenant-77', 'Accept-Language': 'zh-CN', 'User-Agent': 'ggid-react-native-sdk/0.1.0', Accept: 'application/json' });
    }
    expect(headersOf(h.transport.calls[0]).Authorization).toBeUndefined();
    expect(headersOf(h.transport.calls[1]).Authorization).toBe('Bearer access-1');
  });
});
