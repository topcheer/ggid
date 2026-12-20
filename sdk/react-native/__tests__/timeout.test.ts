import { GGIDError } from '../src/errors';
import { GGIDClient } from '../src/client';
import { createFetchTransport } from '../src/adapters/fetchTransport';
import { createNodeCrypto } from '../src/adapters/nodeCrypto';
import { GGIDHttpRequest, GGIDHttpResponse } from '../src/types';
import { CONFIG, FakeTransport, NOW, jsonResponse, makeHarness, storedSession, tokenResponse } from './helpers';

// The test tsconfig has no DOM / Node lib: the global timer is declared for the slow transports below.
declare function setTimeout(handler: () => void, ms: number): unknown;

/** A transport that records the request and never answers. */
function hangingTransport(): FakeTransport & { seen: GGIDHttpRequest[] } {
  const transport = new FakeTransport();
  const seen: GGIDHttpRequest[] = [];
  transport.respond((req) => {
    seen.push(req);
    return new Promise<GGIDHttpResponse>(() => undefined);
  });
  return Object.assign(transport, { seen });
}

/** A transport that answers after `ms`, like a slow network. */
function slowTransport(ms: number, answer: GGIDHttpResponse): FakeTransport {
  const transport = new FakeTransport();
  transport.respond(() => new Promise<GGIDHttpResponse>((resolve) => setTimeout(resolve.bind(null, answer), ms)));
  return transport;
}

async function failure(promise: Promise<unknown>): Promise<GGIDError> {
  const error = (await promise.then(
    () => null,
    (e: unknown) => e,
  )) as GGIDError | null;
  expect(error).toBeInstanceOf(GGIDError);
  return error as GGIDError;
}

describe('request timeout (config.fetchTimeoutMs)', () => {
  it('a transport that never answers fails as network_error after fetchTimeoutMs, with the signal aborted', async () => {
    const transport = hangingTransport();
    const h = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 30 }, deps: { transport } });

    const error = await failure(h.client.socialConnectors());

    expect(error.code).toBe('network_error');
    expect(error.message).toBe('The request timed out after 30 ms (GET https://auth.ggid.dev/api/v1/auth/social/connectors).');
    expect(error.cause).toBeUndefined();
    const req = transport.seen[0];
    expect(req.signal).toBeDefined();
    expect(req.signal?.aborted).toBe(true);
  });

  it('every request carries a signal that is not aborted while the request completes in time', async () => {
    const transport = new FakeTransport();
    const h = makeHarness({ deps: { transport } });
    transport.respondTo({ urlIncludes: '/connectors' }, (req) => {
      expect(req.signal?.aborted).toBe(false);
      return jsonResponse(200, { connectors: [] });
    });
    await expect(h.client.socialConnectors()).resolves.toEqual([]);
    expect(transport.calls[0].signal).toBeDefined();
  });

  it('a slow answer inside the limit is used; 0 disables the timeout altogether', async () => {
    const slow = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 500 }, deps: { transport: slowTransport(40, jsonResponse(200, { connectors: [{ id: 'google', name: 'Google', provider: 'google' }] })) } });
    await expect(slow.client.socialConnectors()).resolves.toHaveLength(1);

    const unbounded = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 0 }, deps: { transport: slowTransport(40, jsonResponse(200, { connectors: [] })) } });
    await expect(unbounded.client.socialConnectors()).resolves.toEqual([]);
  });

  it('a refresh that times out (refreshTimeoutMs set) is network_error and leaves the stored session alone - a retry then presents the old token, which the server may refuse as a replay', async () => {
    const h = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 20, refreshTimeoutMs: 20 }, deps: { transport: hangingTransport() } });
    await h.store.save({
      accessToken: 'stored-access',
      refreshToken: 'timeout-refresh',
      expiresAt: NOW + 30_000,
      clientId: CONFIG.clientId,
      tenantId: '332f0d75-66df-48c5-8bb7-a50dc04e3962',
    });
    expect((await failure(h.client.refresh())).code).toBe('network_error');
    expect(h.store.value?.refreshToken).toBe('timeout-refresh');
    // The shared flight is forgotten after the failure: a retry is a new request.
    const retry = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 20 } });
    await retry.store.save(storedSession({ refreshToken: 'timeout-refresh', expiresAt: NOW + 30_000 }));
    retry.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, { access_token: 'fresh', expires_in: 900 }));
    await expect(retry.client.refresh()).resolves.toMatchObject({ accessToken: 'fresh' });
    expect(retry.transport.count('/oauth/token')).toBe(1);
  });

  it('by default the token refresh has no timeout: a slow token answer beyond fetchTimeoutMs is used, while other requests give up', async () => {
    const slow = slowTransport(60, jsonResponse(200, tokenResponse({ access_token: 'slow-access' })));
    const h = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 20 }, deps: { transport: slow } });
    await h.store.save(storedSession({ expiresAt: NOW + 30_000 }));

    await expect(h.client.refresh()).resolves.toMatchObject({ accessToken: 'slow-access' });
    expect(slow.count('/oauth/token')).toBe(1);
    // Every other request keeps the 20 ms limit.
    expect((await failure(h.client.socialConnectors())).code).toBe('network_error');
  });

  it('works as a timer race where the runtime has no AbortController: no signal, still network_error', async () => {
    const globals = globalThis as { AbortController?: unknown };
    const saved = globals.AbortController;
    delete globals.AbortController;
    try {
      const transport = hangingTransport();
      const h = makeHarness({ config: { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 20 }, deps: { transport } });
      expect((await failure(h.client.socialConnectors())).code).toBe('network_error');
      expect(transport.seen[0].signal).toBeUndefined();
    } finally {
      globals.AbortController = saved;
    }
  });
});

describe('createFetchTransport forwards the abort signal', () => {
  type Init = Record<string, unknown>;

  it('passes req.signal as init.signal and lets a hanging fetch be aborted by it', async () => {
    const calls: Array<{ url: string; init: Init }> = [];
    const fetchImpl = async (url: string, init?: Init): Promise<{ status: number; headers: { forEach(cb: (v: string, k: string) => void): void }; text(): Promise<string> }> => {
      calls.push({ url, init: init ?? {} });
      const signal = init?.signal as { aborted: boolean; addEventListener(type: 'abort', listener: () => void): void } | undefined;
      return new Promise((_resolve, reject) => {
        signal?.addEventListener('abort', () => {
          const error = new Error('The operation was aborted') as Error & { name: string };
          error.name = 'AbortError';
          reject(error);
        });
      });
    };
    const transport = createFetchTransport(fetchImpl as never);
    const client = new GGIDClient({ clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback', fetchTimeoutMs: 20 }, { transport, store: makeHarness().store, crypto: createNodeCrypto(), now: () => NOW });

    const error = await failure(client.socialConnectors());

    expect(error.code).toBe('network_error');
    expect(error.message).toContain('timed out after 20 ms');
    expect(calls[0].url).toBe('https://auth.ggid.dev/api/v1/auth/social/connectors?client_id=client-123');
    expect(calls[0].init.signal).toBeDefined();
    expect((calls[0].init.signal as { aborted: boolean }).aborted).toBe(true);
    expect(calls[0].init.redirect).toBe('manual');
  });

  it('without a request signal none is passed', async () => {
    const inits: Init[] = [];
    const fetchImpl = async (url: string, init?: Init): Promise<{ status: number; headers: { forEach(cb: (v: string, k: string) => void): void }; text(): Promise<string> }> => {
      inits.push(init ?? {});
      return { status: 200, headers: { forEach: () => undefined }, text: async () => '{"connectors":[]}' };
    };
    await createFetchTransport(fetchImpl as never).request({ method: 'GET', url: 'https://auth.ggid.dev/x' });
    expect(inits[0]).not.toHaveProperty('signal');
    expect(inits[0].redirect).toBe('manual');
  });
});
