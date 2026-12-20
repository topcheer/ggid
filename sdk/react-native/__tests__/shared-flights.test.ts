import { GGIDClient } from '../src/client';
import { createMemoryStore } from '../src/adapters/memoryStore';
import { createNodeCrypto } from '../src/adapters/nodeCrypto';
import { GGIDClientDeps, GGIDSessionStore } from '../src/types';
import { CONFIG, FakeTransport, NOW, jsonResponse, makeHarness, storedSession, tokenResponse } from './helpers';

const TOKEN = '/oauth/token';
const REVOKE = '/oauth/revoke';

/** A second client over the given pieces - what `useMemo(() => new GGIDClient(...))` in another component produces. */
function anotherClient(transport: FakeTransport, store: GGIDSessionStore, overrides: Partial<GGIDClientDeps> = {}): GGIDClient {
  return new GGIDClient(CONFIG, { transport, store, crypto: createNodeCrypto(), now: () => NOW, ...overrides });
}

describe('refresh flights shared across instances', () => {
  it('two clients over one store and one refresh token perform ONE token request and both get the rotated session', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'shared-token-1' }));
    const other = anotherClient(h.transport, h.store);
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse({ access_token: 'rotated-access', refresh_token: 'rotated-refresh' })));

    const [a, b] = await Promise.all([h.client.validSession(), other.validSession()]);

    expect(h.transport.count(TOKEN)).toBe(1);
    expect(a).toMatchObject({ accessToken: 'rotated-access', refreshToken: 'rotated-refresh' });
    expect(b).toEqual(a);
    expect(h.store.value?.refreshToken).toBe('rotated-refresh');
  });

  it('the second instance joins even when it loads the session before the first one saved the rotation', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'shared-token-2' }));
    const other = anotherClient(h.transport, h.store);
    let served = 0;
    h.transport.respondTo({ urlIncludes: TOKEN }, async () => {
      served += 1;
      // Both callers have loaded the stored session by now: the second must still find the shared flight.
      await Promise.resolve();
      return jsonResponse(200, tokenResponse({ access_token: `access-${served}`, refresh_token: `refresh-${served}` }));
    });

    const sessions = await Promise.all([h.client.refresh(), other.refresh(), h.client.refresh(), other.refresh()]);

    // Four forced refreshes, two instances: strictly serialised rotations, never two in flight for one token.
    // Both first callers share the first rotation; both second callers the second.
    expect(h.transport.count(TOKEN)).toBe(2);
    expect(sessions.map((s) => s.refreshToken)).toEqual(['refresh-1', 'refresh-1', 'refresh-2', 'refresh-2']);
    expect(h.store.value?.refreshToken).toBe('refresh-2');
  });

  it('a separate copy of the session (another store) adopts the rotated session, so its next refresh presents the new token', async () => {
    const h = makeHarness();
    const otherStore = createMemoryStore();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'shared-token-3' }));
    await otherStore.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'shared-token-3' }));
    const other = anotherClient(h.transport, otherStore);
    h.transport.respondTo({ urlIncludes: TOKEN }, (req) => {
      const body = (req.body as string) ?? '';
      if (body.includes('refresh_token=shared-token-3')) return jsonResponse(200, tokenResponse({ access_token: 'rotated-access', refresh_token: 'rotated-refresh', expires_in: 3600 }));
      return jsonResponse(400, { error: 'invalid_grant', error_description: 'refresh token reused' });
    });

    const [a, b] = await Promise.all([h.client.validSession(), other.validSession()]);

    expect(h.transport.count(TOKEN)).toBe(1);
    expect(a).toMatchObject({ accessToken: 'rotated-access' });
    expect(b).toEqual(a);
    expect(otherStore.value?.refreshToken).toBe('rotated-refresh');

    // Later, the second instance's own refresh uses the rotated token - the spent one would revoke the family.
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse({ access_token: 'second-access', refresh_token: 'second-refresh' })));
    await other.refresh();
    expect(h.transport.count(TOKEN)).toBe(2);
    expect(h.transport.callsTo(TOKEN)[1].body).toContain('refresh_token=rotated-refresh');
  });

  it('a refusal of the shared refresh fails every instance the same way and clears the store once', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'shared-token-4' }));
    const other = anotherClient(h.transport, h.store);
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(400, { error: 'invalid_grant', error_description: 'refresh token reused' }));

    const results = await Promise.allSettled([h.client.validSession(), other.validSession()]);

    expect(h.transport.count(TOKEN)).toBe(1);
    for (const result of results) {
      expect(result.status).toBe('rejected');
      expect((result as PromiseRejectedResult).reason).toMatchObject({ code: 'session_expired' });
    }
    expect(h.store.value).toBeNull();
  });

  it('a shared flight is forgotten once settled: the next refresh of the rotated token is a new request', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'shared-token-5' }));
    const other = anotherClient(h.transport, h.store);
    h.transport.respondTo({ urlIncludes: TOKEN }, (req) => {
      const step = (req.body as string).includes('shared-token-5') ? 1 : 2;
      return jsonResponse(200, tokenResponse({ access_token: `access-${step}`, refresh_token: `refresh-${step}` }));
    });

    await Promise.all([h.client.validSession(), other.validSession()]);
    expect(h.transport.count(TOKEN)).toBe(1);
    await h.client.refresh();
    expect(h.transport.count(TOKEN)).toBe(2);
    expect(h.store.value?.refreshToken).toBe('refresh-2');
  });

  it('is still one request per instance for different refresh tokens (two users, two stores)', async () => {
    const h = makeHarness();
    const otherStore = createMemoryStore();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'user-a' }));
    await otherStore.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'user-b' }));
    const other = anotherClient(h.transport, otherStore);
    h.transport.respondTo({ urlIncludes: TOKEN }, (req) => {
      const user = (req.body as string).includes('user-a') ? 'a' : 'b';
      return jsonResponse(200, tokenResponse({ access_token: `access-${user}`, refresh_token: `refresh-${user}` }));
    });

    await Promise.all([h.client.validSession(), other.validSession()]);

    expect(h.transport.count(TOKEN)).toBe(2);
    expect(h.store.value?.refreshToken).toBe('refresh-a');
    expect(otherStore.value?.refreshToken).toBe('refresh-b');
  });
});

describe('signOut single-flight per client key', () => {
  it('two instances over one store revoke each token once and report the same', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ refreshToken: 'signout-shared-1' }));
    const other = anotherClient(h.transport, h.store);
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));

    const reports = await Promise.all([h.client.signOut(), other.signOut()]);

    expect(reports).toEqual([
      { accessTokenRevoked: true, refreshTokenRevoked: true },
      { accessTokenRevoked: true, refreshTokenRevoked: true },
    ]);
    expect(h.transport.callsTo(REVOKE)).toHaveLength(2);
    expect(h.store.value).toBeNull();
  });

  it('a second signOut after the first finished (same store) sends nothing', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ refreshToken: 'signout-shared-2' }));
    const other = anotherClient(h.transport, h.store);
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));
    await h.client.signOut();
    await expect(other.signOut()).resolves.toEqual({ accessTokenRevoked: false, refreshTokenRevoked: false });
    expect(h.transport.callsTo(REVOKE)).toHaveLength(2);
  });

  it('a separate copy of the session is signed out of its own store as well', async () => {
    const h = makeHarness();
    const otherStore = createMemoryStore();
    await h.store.save(storedSession({ refreshToken: 'signout-shared-3a' }));
    await otherStore.save(storedSession({ refreshToken: 'signout-shared-3b' }));
    const other = anotherClient(h.transport, otherStore);
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));

    const reports = await Promise.all([h.client.signOut(), other.signOut()]);

    expect(reports).toEqual([
      { accessTokenRevoked: true, refreshTokenRevoked: true },
      { accessTokenRevoked: true, refreshTokenRevoked: true },
    ]);
    expect(h.transport.callsTo(REVOKE)).toHaveLength(4);
    expect(h.store.value).toBeNull();
    expect(otherStore.value).toBeNull();
  });

  it('the shared signOut never throws, even when the store cannot be read', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ refreshToken: 'signout-shared-4' }));
    const broken = anotherClient(h.transport, h.store, {
      store: {
        load: (): never => {
          throw new Error('keychain locked');
        },
        save: (): void => undefined,
        clear: (): void => undefined,
      },
    });
    h.transport.respondTo({ urlIncludes: REVOKE }, () => jsonResponse(200, {}));
    const [a, b] = await Promise.all([h.client.signOut(), broken.signOut()]);
    expect(a).toEqual({ accessTokenRevoked: true, refreshTokenRevoked: true });
    expect(b).toEqual(a);
  });
});

describe('one instance per app is still what the README recommends', () => {
  it('a single instance keeps its own serialisation: ten callers, one request, one stored rotation', async () => {
    const h = makeHarness();
    await h.store.save(storedSession({ expiresAt: NOW + 30_000, refreshToken: 'single-instance' }));
    h.transport.respondTo({ urlIncludes: TOKEN }, () => jsonResponse(200, tokenResponse()));
    const sessions = await Promise.all(Array.from({ length: 10 }, () => h.client.validSession()));
    expect(h.transport.count(TOKEN)).toBe(1);
    expect(sessions.every((s) => s.accessToken === 'access-1')).toBe(true);
  });
});
