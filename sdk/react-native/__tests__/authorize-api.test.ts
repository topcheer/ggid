import { GGIDClient, GGIDConfig } from '../src';
import { GGIDError } from '../src/errors';
import { CONFIG, ISSUER, REDIRECT_URI, appleCredential, formOf, headersOf, jsonResponse, makeHarness, redirectResponse, textResponse, tokenResponse } from './helpers';

const NATIVE = '/api/v1/auth/social/apple/native';
const AUTHORIZE = '/oauth/authorize';
const API: GGIDConfig = { ...CONFIG, authorizeRedirect: 'api' };

/** The state of the sign-in attempt, as the native request posted it. */
function stateOf(h: ReturnType<typeof makeHarness>): string {
  return String(JSON.parse(String(h.transport.callsTo(NATIVE)[0].body)).state);
}

/** A harness in `'api'` mode: the sheet answers, the native endpoint redirects to authorize with a ticket, the token endpoint answers. */
function apiHarness(config: GGIDConfig = API) {
  const h = makeHarness({ config, apple: [appleCredential()] });
  h.transport.respondTo({ urlIncludes: NATIVE }, () => jsonResponse(200, { redirect: `${ISSUER}${AUTHORIZE}?auth_ticket=ticket-1` }));
  h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));
  return h;
}

function authorized(h: ReturnType<typeof makeHarness>, code = 'the-code'): ReturnType<typeof jsonResponse> {
  return jsonResponse(200, { status: 'authorized', redirect: `${REDIRECT_URI}?code=${code}&state=${stateOf(h)}`, state: stateOf(h) });
}

async function rejectCode(promise: Promise<unknown>): Promise<GGIDError> {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  );
  expect(error).toBeInstanceOf(GGIDError);
  return error as GGIDError;
}

describe("authorizeRedirect: 'api' - the Sign in with Apple redirect is followed without a browser", () => {
  it('a known account: the authorize endpoint is asked as an API client, its JSON answer carries the code, the browser never opens', async () => {
    const h = apiHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, () => authorized(h));

    const session = await h.client.signInWithApple();
    expect(session).not.toBeNull();

    expect(h.webAuth.opened).toHaveLength(0);
    const asked = h.transport.callsTo(AUTHORIZE);
    expect(asked).toHaveLength(1);
    expect(asked[0].method).toBe('GET');
    expect(asked[0].url).toBe(`${ISSUER}${AUTHORIZE}?auth_ticket=ticket-1&response_mode=json`);
    expect(headersOf(asked[0]).Accept).toBe('application/json');
    expect(formOf(h.transport.callsTo('/oauth/token')[0])).toMatchObject({ grant_type: 'authorization_code', code: 'the-code', redirect_uri: REDIRECT_URI });
    expect(session?.signInProvider).toBe('apple');
    expect(h.store.value).toBe(session);
  });

  it('a consent the account has not given yet is approved the same way (automaticallyApproveConsent, the default): two asks, still no browser', async () => {
    const h = apiHarness();
    h.transport.respondTo({ urlIncludes: `${AUTHORIZE}?auth_ticket` }, () =>
      jsonResponse(200, {
        status: 'consent_required',
        client_id: CONFIG.clientId,
        client_name: 'Modelora',
        requested_scopes: ['openid', 'offline_access'],
        state: stateOf(h),
        consent_url: `${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-2&response_mode=json`,
      }),
    );
    h.transport.respondTo({ urlIncludes: 'consent=consent-1' }, () => authorized(h));

    const session = await h.client.signInWithApple();
    expect(session).not.toBeNull();

    expect(h.webAuth.opened).toHaveLength(0);
    const asked = h.transport.callsTo(AUTHORIZE);
    expect(asked.map((call) => call.url)).toEqual([
      `${ISSUER}${AUTHORIZE}?auth_ticket=ticket-1&response_mode=json`,
      // The consent link the service hands out already carries the mode: it is not asked for twice.
      `${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-2&response_mode=json`,
    ]);
    expect(formOf(h.transport.callsTo('/oauth/token')[0]).code).toBe('the-code');
    expect(session?.signInProvider).toBe('apple');
  });

  it("with automaticallyApproveConsent off the consent is the app's: consent_required carries the request and its attempt, approveConsent finishes without a browser", async () => {
    const h = apiHarness({ ...API, automaticallyApproveConsent: false });
    h.transport.respondTo({ urlIncludes: `${AUTHORIZE}?auth_ticket` }, () =>
      jsonResponse(200, {
        status: 'consent_required',
        client_name: 'Modelora',
        requested_scopes: ['openid', 'profile', 'email', 'offline_access'],
        state: stateOf(h),
        consent_url: `${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-2`,
      }),
    );

    const error = await rejectCode(h.client.signInWithApple());
    expect(error.code).toBe('consent_required');
    expect(error.consent).toBeDefined();
    expect(error.consent?.consentUrl).toBe(`${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-2`);
    expect(error.consent?.clientName).toBe('Modelora');
    expect(error.consent?.requestedScopes).toEqual(['openid', 'profile', 'email', 'offline_access']);
    expect(error.consent?.state).toBe(stateOf(h));
    expect(error.consent?.attempt).toBeDefined();
    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
    expect(h.webAuth.opened).toHaveLength(0);

    h.transport.respondTo({ urlIncludes: 'consent=consent-1' }, () => authorized(h));
    const session = await h.client.approveConsent(error.consent!);
    expect(h.webAuth.opened).toHaveLength(0);
    expect(h.transport.callsTo(AUTHORIZE).map((call) => call.url)).toEqual([
      `${ISSUER}${AUTHORIZE}?auth_ticket=ticket-1&response_mode=json`,
      `${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-2&response_mode=json`,
    ]);
    expect(session?.signInProvider).toBe('apple');
  });

  it('a page instead of JSON is the hosted login page: the ticket was not honoured', async () => {
    const h = apiHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, () => textResponse(200, '<!DOCTYPE html><title>Sign in</title>'));

    const error = await rejectCode(h.client.signInWithApple());
    expect(error.code).toBe('auth_ticket_rejected');
    expect(h.webAuth.opened).toHaveLength(0);
    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
  });

  it('a runtime that can read a 3xx Location gets the code from it just the same', async () => {
    const h = apiHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, () => redirectResponse(`${REDIRECT_URI}?code=from-location&state=${stateOf(h)}`));

    await h.client.signInWithApple();

    expect(formOf(h.transport.callsTo('/oauth/token')[0]).code).toBe('from-location');
    expect(h.webAuth.opened).toHaveLength(0);
  });

  it('an answer that echoes another state is refused before any code is exchanged', async () => {
    const h = apiHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, () => jsonResponse(200, { status: 'authorized', redirect: `${REDIRECT_URI}?code=the-code&state=someone-elses` }));

    const error = await rejectCode(h.client.signInWithApple());
    expect(error.code).toBe('invalid_state');
    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
  });

  it("the default stays 'browser': the authorize URL goes to the browser session, nothing is asked of the endpoint directly", async () => {
    let h: ReturnType<typeof makeHarness>;
    h = makeHarness({ apple: [appleCredential()], answers: [() => `${REDIRECT_URI}?code=the-code&state=${stateOf(h)}`] });
    h.transport.respondTo({ urlIncludes: NATIVE }, () => jsonResponse(200, { redirect: `${ISSUER}${AUTHORIZE}?auth_ticket=ticket-1` }));
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));

    await h.client.signInWithApple();

    expect(h.webAuth.opened).toHaveLength(1);
    expect(h.webAuth.opened[0].url).toContain('auth_ticket=ticket-1');
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
  });

  it('an answer that redirects elsewhere than the registered redirectUri is refused before any code is read', async () => {
    const h = apiHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, () =>
      jsonResponse(200, { status: 'authorized', redirect: `https://elsewhere.example/callback?code=the-code&state=${stateOf(h)}` }),
    );

    const error = await rejectCode(h.client.signInWithApple());
    expect(error.code).toBe('invalid_request');
    expect(error.message).toMatch(/registered redirectUri/);
    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
    expect(h.webAuth.opened).toHaveLength(0);
  });

  it('a code with characters that are percent-encoded comes through decoded - from the JSON body and from a Location', async () => {
    const code = 'c+de=/x';
    for (const answer of [
      (state: string) => jsonResponse(200, { status: 'authorized', redirect: `${REDIRECT_URI}?code=${encodeURIComponent(code)}&state=${state}`, state }),
      (state: string) => redirectResponse(`${REDIRECT_URI}?code=${encodeURIComponent(code)}&state=${state}`),
    ]) {
      const h = apiHarness();
      h.transport.respondTo({ urlIncludes: AUTHORIZE }, () => answer(stateOf(h)));

      await h.client.signInWithApple();

      expect(formOf(h.transport.callsTo('/oauth/token')[0]).code).toBe(code);
      expect(h.webAuth.opened).toHaveLength(0);
    }
  });

  it('the mode is checked with the rest of the configuration', () => {
    expect(() => new GGIDClient({ ...CONFIG, authorizeRedirect: 'sideways' as 'api' })).toThrow(/authorizeRedirect must be one of browser, api/);
  });
});
