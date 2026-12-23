import { GGIDError } from '../src/errors';
import { GGIDHttpResponse, GGIDTokenResponse, SIGN_OUT_WAIT_CEILING_MS } from '../src/types';
import { CONFIG, FakeTransport, NOW, formOf, jsonResponse, makeHarness, storedSession, tokenResponse } from './helpers';

const TOKEN = '/oauth/token';
const REVOKE = '/oauth/revoke';

/** A token endpoint that answers only when the test says so. */
function deferredToken(transport: FakeTransport): { answer: (body: Partial<GGIDTokenResponse>) => void; requested: Promise<void> } {
  let answer: (response: GGIDHttpResponse) => void = () => undefined;
  let notify: () => void = () => undefined;
  const requested = new Promise<void>((resolve) => {
    notify = resolve;
  });
  transport.respondTo({ urlIncludes: TOKEN }, () => {
    notify();
    return new Promise<GGIDHttpResponse>((resolve) => {
      answer = resolve;
    });
  });
  return { answer: (body) => answer(jsonResponse(200, tokenResponse(body))), requested };
}

async function failure(promise: Promise<unknown>): Promise<GGIDError> {
  const error = (await promise.then(
    () => null,
    (e: unknown) => e,
  )) as GGIDError | null;
  expect(error).toBeInstanceOf(GGIDError);
  return error as GGIDError;
}

function revokedTokens(transport: FakeTransport): string[] {
  return transport.callsTo(REVOKE).map((call) => formOf(call).token);
}

describe('sign-out racing a refresh', () => {
  it('a refresh in flight finishes first: the sign-out revokes the rotated tokens and reports both revocations', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000 }));
    const token = deferredToken(h.transport);
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));

    const refreshing = h.client.validSession();
    await token.requested;
    const signingOut = h.client.signOut();
    token.answer({ access_token: 'late-access', refresh_token: 'late-refresh' });

    await expect(refreshing).resolves.toMatchObject({ refreshToken: 'late-refresh' });
    await expect(signingOut).resolves.toEqual({ accessTokenRevoked: true, refreshTokenRevoked: true });
    expect(h.store.value).toBeNull();
    expect(revokedTokens(h.transport)).toEqual(['late-refresh', 'late-access']);
  });

  it('a refresh that outlives the sign-out (which waits for at most fetchTimeoutMs) cannot bring the session back: its answer is not stored, its tokens are revoked, it ends as session_expired', async () => {
    const h = makeHarness({ config: { ...CONFIG, fetchTimeoutMs: 20 } });
    await h.store.save(storedSession({ expiresAt: NOW + 30_000 }));
    const token = deferredToken(h.transport);
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));

    const refreshing = h.client.validSession();
    const refreshError = failure(refreshing);
    await token.requested;
    await expect(h.client.signOut()).resolves.toEqual({ accessTokenRevoked: true, refreshTokenRevoked: true });
    expect(h.store.value).toBeNull();

    // The token endpoint answers now - after the sign-out is over.
    token.answer({ access_token: 'late-access', refresh_token: 'late-refresh' });
    expect((await refreshError).code).toBe('session_expired');
    expect(h.store.value).toBeNull();
    expect(revokedTokens(h.transport)).toEqual(['stored-refresh', 'stored-access', 'late-refresh']);
  });

  it('a refresh that starts while the sign-out is still revoking is refused without a token request', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000 }));
    let revocations = 0;
    let release: () => void = () => undefined;
    let firstRequested: () => void = () => undefined;
    const firstRevocation = new Promise<void>((resolve) => {
      firstRequested = resolve;
    });
    h.transport.respondTo({ urlIncludes: REVOKE }, async () => {
      revocations += 1;
      if (revocations === 1) {
        firstRequested();
        await new Promise<void>((resolve) => {
          release = resolve;
        });
      }
      return jsonResponse(200, {});
    });

    const signingOut = h.client.signOut();
    await firstRevocation;
    // The store still holds the session while its revocation is in the air.
    expect(h.store.value).not.toBeNull();
    expect((await failure(h.client.validSession())).code).toBe('session_expired');
    expect((await failure(h.client.refresh())).code).toBe('session_expired');
    expect(h.transport.count(TOKEN)).toBe(0);

    release();
    await expect(signingOut).resolves.toEqual({ accessTokenRevoked: true, refreshTokenRevoked: true });
    expect(h.store.value).toBeNull();
    // Afterwards a refresh is simply session_expired - nothing is stored.
    expect((await failure(h.client.refresh())).code).toBe('session_expired');
  });

  it('clearSession ends a refresh in flight the same way: its answer is not stored', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000 }));
    const token = deferredToken(h.transport);
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));

    const refreshing = h.client.validSession();
    const refreshError = failure(refreshing);
    await token.requested;
    await h.client.clearSession();
    token.answer({ access_token: 'late-access', refresh_token: 'late-refresh' });

    expect((await refreshError).code).toBe('session_expired');
    expect(h.store.value).toBeNull();
    expect(revokedTokens(h.transport)).toEqual(['late-refresh']);
  });

  it('deleteAccount: a refresh in flight cannot restore the deleted account either', async () => {
    const h = makeHarness();
    // Valid for long: deleteAccount's own validSession() must not queue behind the forced refresh below.
    await h.store.save(storedSession());
    const token = deferredToken(h.transport);
    h.transport.respondTo({ urlIncludes: '/api/v1/auth/account/delete' }, () => jsonResponse(200, {}));

    const refreshing = h.client.refresh();
    const refreshError = failure(refreshing);
    await token.requested;
    // deleteAccount needs a valid session: the stored one is still valid here.
    await h.client.deleteAccount({ password: 'correct horse' });
    expect(h.store.value).toBeNull();
    token.answer({ access_token: 'late-access', refresh_token: 'late-refresh' });

    expect((await refreshError).code).toBe('session_expired');
    expect(h.store.value).toBeNull();
  });

  it('with fetchTimeoutMs 0 a hanging refresh does not hold the sign-out for good: the wait ends at the 60 s ceiling', async () => {
    const h = makeHarness({ config: { ...CONFIG, fetchTimeoutMs: 0 } });
    await h.store.save(storedSession({ expiresAt: NOW + 30_000 }));
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));
    const token = deferredToken(h.transport);
    const refreshing = h.client.validSession();
    const refreshError = failure(refreshing);
    await token.requested;

    jest.useFakeTimers();
    try {
      let settled = false;
      const signingOut = h.client.signOut().then((result) => {
        settled = true;
        return result;
      });
      // Well inside the ceiling: the refresh hangs, the sign-out keeps waiting.
      await jest.advanceTimersByTimeAsync(SIGN_OUT_WAIT_CEILING_MS - 1_000);
      expect(settled).toBe(false);
      await jest.advanceTimersByTimeAsync(1_001);
      await expect(signingOut).resolves.toEqual({ accessTokenRevoked: true, refreshTokenRevoked: true });
    } finally {
      jest.useRealTimers();
    }
    expect(h.store.value).toBeNull();
    // The hanging refresh still cannot come back.
    token.answer({ access_token: 'late-access', refresh_token: 'late-refresh' });
    expect((await refreshError).code).toBe('session_expired');
  });
});
