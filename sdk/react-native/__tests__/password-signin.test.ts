import { GGIDConfig, GGIDHttpRequest, GGIDHttpResponse, GGIDSession, GGIDSessionStore } from '../src';
import { GGIDError } from '../src/errors';
import { parseQuery } from '../src/form';
import { VERIFIER_PATTERN, challengeFor } from '../src/pkce';
import { createNodeCrypto } from '../src/adapters/nodeCrypto';
import { createMemoryStore } from '../src/adapters/memoryStore';
import { DEFAULT_TENANT_ID } from '../src/types';
import { CONFIG, ISSUER, REDIRECT_URI, formOf, headersOf, jsonResponse, jsonOf, makeHarness, textResponse, tokenResponse } from './helpers';

const VERIFY = '/api/v1/auth/verify';
const AUTHORIZE = '/oauth/authorize';
const API: GGIDConfig = { ...CONFIG, authorizeRedirect: 'api' };
const PASSWORD = 'correct horse battery staple';
const CREDENTIALS = { username: 'ada', password: PASSWORD };
const crypto = createNodeCrypto();

/** The auth service's verify answer for a known account (`verifyCredentials`): a one-time ticket. */
function ticketResponse(ticket = 'ticket-1'): GGIDHttpResponse {
  return jsonResponse(200, { user_id: 'user-1', tenant_id: DEFAULT_TENANT_ID, username: 'ada', mfa_required: false, auth_ticket: ticket });
}

/** `writeError`: the service's envelope, `{error: {code, message, request_id}}`. */
function envelope(status: number, message: string, code = 'permission_denied'): GGIDHttpResponse {
  return jsonResponse(status, { error: { code, message, request_id: 'req-1' } });
}

/** The authorize endpoint's answer to an API client: the client's callback with the code, echoing the request's state. */
function authorizedApi(req: GGIDHttpRequest): GGIDHttpResponse {
  const state = parseQuery(req.url).state ?? '';
  return jsonResponse(200, { status: 'authorized', redirect: `${REDIRECT_URI}?code=the-code&state=${state}`, state });
}

/** A harness in `'api'` mode: verify answers a ticket, the token endpoint answers a session. */
function passwordHarness(config: GGIDConfig = API): ReturnType<typeof makeHarness> {
  const h = makeHarness({ config });
  h.transport.respondTo({ urlIncludes: VERIFY }, () => ticketResponse());
  h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));
  return h;
}

/** The JSON body of a verify request (the first by default). */
function verifyBody(h: ReturnType<typeof makeHarness>, index = 0): Record<string, unknown> {
  return jsonOf(h.transport.callsTo(VERIFY)[index]);
}

/** A verify handler: a ticket once a code is sent, otherwise the service's "MFA required". */
function mfaThenTicket(req: GGIDHttpRequest): GGIDHttpResponse {
  return typeof req.body === 'string' && req.body.includes('"mfa_code"') ? ticketResponse('ticket-2') : envelope(403, 'MFA required');
}

async function rejectCode(promise: Promise<unknown>): Promise<GGIDError> {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  );
  expect(error).toBeInstanceOf(GGIDError);
  return error as GGIDError;
}

describe('signInWithPassword - verify, authorize with the ticket, exchange the code', () => {
  it("authorizeRedirect: 'api': POST /api/v1/auth/verify with the credentials and the tenant, GET /oauth/authorize with the ticket in the URL and response_mode=json, the code exchanged, the session stored - no browser", async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, authorizedApi);

    const session = await h.client.signInWithPassword(CREDENTIALS);

    // The credential check the hosted login page performs: a JSON body with exactly the Swift SDK's fields, the tenant in the header too.
    const verify = h.transport.callsTo(VERIFY);
    expect(verify).toHaveLength(1);
    expect(verify[0].method).toBe('POST');
    expect(verify[0].url).toBe(`${ISSUER}${VERIFY}`);
    expect(headersOf(verify[0])['Content-Type']).toBe('application/json');
    expect(headersOf(verify[0])['X-Tenant-ID']).toBe(DEFAULT_TENANT_ID);
    expect(headersOf(verify[0]).Authorization).toBeUndefined();
    expect(jsonOf(verify[0])).toEqual({ username: 'ada', password: PASSWORD, tenant_id: DEFAULT_TENANT_ID });

    // The authorize step the Apple flow uses too: the ticket beside the usual PKCE parameters, asked as an API client.
    const asked = h.transport.callsTo(AUTHORIZE);
    expect(asked).toHaveLength(1);
    expect(asked[0].method).toBe('GET');
    expect(headersOf(asked[0]).Accept).toBe('application/json');
    expect(asked[0].url.startsWith(`${ISSUER}${AUTHORIZE}?`)).toBe(true);
    const query = parseQuery(asked[0].url);
    expect(query).toMatchObject({
      response_type: 'code',
      client_id: CONFIG.clientId,
      redirect_uri: REDIRECT_URI,
      scope: 'openid profile email offline_access',
      code_challenge_method: 'S256',
      auth_ticket: 'ticket-1',
      response_mode: 'json',
    });
    expect(query.code_challenge).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(query.state).toMatch(/^[A-Za-z0-9_-]{32}$/);

    // The code is exchanged with the verifier behind that challenge, and the session is stored like any other.
    const form = formOf(h.transport.callsTo('/oauth/token')[0]);
    expect(form).toMatchObject({ grant_type: 'authorization_code', code: 'the-code', redirect_uri: REDIRECT_URI, client_id: CONFIG.clientId });
    expect(form.code_verifier).toMatch(VERIFIER_PATTERN);
    expect(challengeFor(crypto, form.code_verifier)).toBe(query.code_challenge);
    expect(h.webAuth.opened).toHaveLength(0);
    expect(session.accessToken).toBe('access-1');
    expect(session.signInProvider).toBeUndefined();
    expect(h.store.value).toBe(session);
    await expect(h.client.currentSession()).resolves.toEqual(session);
  });

  it("the default 'browser': the authorize URL with the ticket goes to the browser session, the callback is exchanged, nothing is asked of the endpoint directly", async () => {
    let h: ReturnType<typeof makeHarness>;
    h = makeHarness({ answers: [(url) => `${REDIRECT_URI}?code=from-browser&state=${parseQuery(url).state ?? ''}`] });
    h.transport.respondTo({ urlIncludes: VERIFY }, () => ticketResponse());
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));

    const session = await h.client.signInWithPassword(CREDENTIALS);

    expect(h.webAuth.opened).toHaveLength(1);
    const opened = h.webAuth.opened[0];
    expect(opened.redirectUri).toBe(REDIRECT_URI);
    expect(opened.url.startsWith(`${ISSUER}${AUTHORIZE}?`)).toBe(true);
    const query = parseQuery(opened.url);
    expect(query.auth_ticket).toBe('ticket-1');
    expect(query.code_challenge_method).toBe('S256');
    expect(query.response_mode).toBeUndefined();
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
    expect(formOf(h.transport.callsTo('/oauth/token')[0]).code).toBe('from-browser');
    expect(session?.accessToken).toBe('access-1');
    expect(h.store.value?.accessToken).toBe('access-1');
  });

  it('a browser dismissed after the ticket is a cancellation: nothing is exchanged or stored', async () => {
    const h = makeHarness({ answers: [null] });
    h.transport.respondTo({ urlIncludes: VERIFY }, () => ticketResponse());

    await expect(h.client.signInWithPassword(CREDENTIALS)).rejects.toMatchObject({ code: 'social_sign_in_cancelled' });

    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
    expect(h.store.value).toBeNull();
  });

  it('the username may be an e-mail address (trimmed, as typed into a field); the password goes as typed, not trimmed', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, authorizedApi);

    await h.client.signInWithPassword({ username: ' ada@example.com ', password: ' padded secret ' });

    expect(verifyBody(h)).toEqual({ username: 'ada@example.com', password: ' padded secret ', tenant_id: DEFAULT_TENANT_ID });
  });

  it('without a username or a password the call is refused before any request', async () => {
    const h = passwordHarness();

    await expect(h.client.signInWithPassword({ username: '   ', password: 'x' })).rejects.toMatchObject({ code: 'invalid_request' });
    await expect(h.client.signInWithPassword({ username: 'ada', password: '' })).rejects.toMatchObject({ code: 'invalid_request' });

    expect(h.transport.calls).toHaveLength(0);
  });
});

describe('signInWithPassword - consent', () => {
  it('a consent the account has not given yet is followed the same way (automaticallyApproveConsent, the default): two asks, one verify, still no browser', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, (req) => {
      const state = parseQuery(req.url).state ?? '';
      return req.url.includes('consent=consent-1')
        ? authorizedApi(req)
        : jsonResponse(200, {
            status: 'consent_required',
            client_id: CONFIG.clientId,
            client_name: 'Modelora',
            requested_scopes: ['openid', 'offline_access'],
            state,
            // The service's consent_url: the authorize endpoint again, with the consent token and the original state.
            consent_url: `${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-1&state=${state}`,
          });
    });

    const session = await h.client.signInWithPassword(CREDENTIALS);

    expect(session.accessToken).toBe('access-1');
    expect(h.store.value).toBe(session);
    expect(h.webAuth.opened).toHaveLength(0);
    const asks = h.transport.callsTo(AUTHORIZE).map((call) => parseQuery(call.url));
    expect(asks).toHaveLength(2);
    expect(asks[0]).toMatchObject({ auth_ticket: 'ticket-1', response_mode: 'json' });
    expect(asks[0].consent).toBeUndefined();
    // The consent link the service hands out is followed as an API client too.
    expect(asks[1]).toMatchObject({ consent: 'consent-1', auth_ticket: 'ticket-1', response_mode: 'json' });
    expect(h.transport.count(VERIFY)).toBe(1);
    expect(formOf(h.transport.callsTo('/oauth/token')[0]).code).toBe('the-code');
  });

  it("with automaticallyApproveConsent off the consent is the app's: consent_required carries the request and its attempt, approveConsent finishes without a browser", async () => {
    const h = passwordHarness({ ...API, automaticallyApproveConsent: false });
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, (req) => {
      const state = parseQuery(req.url).state ?? '';
      return jsonResponse(200, {
        status: 'consent_required',
        client_name: 'Modelora',
        requested_scopes: ['openid', 'profile', 'email', 'offline_access'],
        state,
        consent_url: `${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-1&state=${state}`,
      });
    });

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('consent_required');
    expect(error.consent).toBeDefined();
    const state = parseQuery(h.transport.callsTo(AUTHORIZE)[0].url).state;
    expect(error.consent?.consentUrl).toBe(`${ISSUER}${AUTHORIZE}?consent=consent-1&auth_ticket=ticket-1&state=${state}`);
    expect(error.consent?.clientName).toBe('Modelora');
    expect(error.consent?.requestedScopes).toEqual(['openid', 'profile', 'email', 'offline_access']);
    expect(error.consent?.state).toBe(state);
    expect(error.consent?.attempt).toBeDefined();
    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
    expect(h.store.value).toBeNull();

    h.transport.respondTo({ urlIncludes: 'consent=consent-1' }, authorizedApi);
    const session = await h.client.approveConsent(error.consent!);

    expect(h.webAuth.opened).toHaveLength(0);
    expect(formOf(h.transport.callsTo('/oauth/token')[0]).code).toBe('the-code');
    expect(session.accessToken).toBe('access-1');
    expect(h.store.value).toBe(session);
  });
});

describe('signInWithPassword - MFA', () => {
  it('mfa_required: the error carries the challenge, nothing is authorized or stored; verifyMFA re-runs verify with mfa_code and completes the sign-in', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, mfaThenTicket);
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, authorizedApi);

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('mfa_required');
    expect(error.message).toBe('MFA required');
    expect(error.status).toBe(403);
    expect(error.requestId).toBe('req-1');
    expect(error.mfaChallenge).toEqual({ username: 'ada', enrollmentRequired: false, methods: ['totp'], attempt: expect.anything() });
    expect(error.cause).toBe(error.mfaChallenge);
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
    expect(h.store.value).toBeNull();

    const session = await h.client.verifyMFA(error.mfaChallenge!, '123456');

    // The same credential check once more, now with the code - then the usual authorize step and exchange.
    expect(h.transport.count(VERIFY)).toBe(2);
    expect(verifyBody(h, 1)).toEqual({ username: 'ada', password: PASSWORD, tenant_id: DEFAULT_TENANT_ID, mfa_code: '123456' });
    const asked = parseQuery(h.transport.callsTo(AUTHORIZE)[0].url);
    expect(asked.auth_ticket).toBe('ticket-2');
    expect(asked.response_mode).toBe('json');
    expect(formOf(h.transport.callsTo('/oauth/token')[0]).code).toBe('the-code');
    expect(h.webAuth.opened).toHaveLength(0);
    expect(session.accessToken).toBe('access-1');
    expect(h.store.value).toBe(session);
  });

  it('the challenge reports what the service named: the methods, and an enrolment it asks for', async () => {
    const h = passwordHarness();
    // The envelope `writeError` writes, with what the service knows about the account's second factor beside it.
    h.transport.respondTo({ urlIncludes: VERIFY }, () => ({
      ...envelope(403, 'MFA required'),
      body: JSON.stringify({ error: { code: 'permission_denied', message: 'MFA required' }, mfa_required: true, enrollment_required: true, methods: ['totp', 'email'] }),
    }));

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('mfa_required');
    expect(error.mfaChallenge).toMatchObject({ username: 'ada', enrollmentRequired: true, methods: ['totp', 'email'] });
  });

  it('a refused code is mfa_required again (401) so the app asks once more; the pending password lives until the sign-in ends', async () => {
    const h = passwordHarness();
    const codes: string[] = [];
    h.transport.respondTo({ urlIncludes: VERIFY }, (req) => {
      const code = String(jsonOf(req).mfa_code ?? '');
      codes.push(code);
      if (code === '') return envelope(403, 'MFA required');
      return code === '123456' ? ticketResponse('ticket-3') : envelope(401, 'invalid MFA code', 'unauthenticated');
    });
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, authorizedApi);

    const first = await rejectCode(h.client.signInWithPassword(CREDENTIALS));
    expect(first.code).toBe('mfa_required');

    const refused = await rejectCode(h.client.verifyMFA(first.mfaChallenge!, '000000'));
    expect(refused.code).toBe('mfa_required');
    expect(refused.status).toBe(401);
    expect(refused.message).toBe('invalid MFA code');
    expect(refused.mfaChallenge).toMatchObject({ username: 'ada', enrollmentRequired: false, methods: ['totp'] });
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);

    const session = await h.client.verifyMFA(refused.mfaChallenge!, '123456');
    expect(codes).toEqual(['', '000000', '123456']);
    expect(parseQuery(h.transport.callsTo(AUTHORIZE)[0].url).auth_ticket).toBe('ticket-3');
    expect(session.accessToken).toBe('access-1');
    expect(h.store.value).toBe(session);
  });

  it('once the sign-in ended the pending password is gone: verifyMFA is invalid_request', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, mfaThenTicket);
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, authorizedApi);
    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));
    await h.client.verifyMFA(error.mfaChallenge!, '123456');

    await expect(h.client.verifyMFA(error.mfaChallenge!, '123456')).rejects.toMatchObject({ code: 'invalid_request', message: /signInWithPassword/ });

    expect(h.transport.count(VERIFY)).toBe(2);
  });

  it('a sign-out drops the pending password with the attempt', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, () => envelope(403, 'MFA required'));
    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    await h.client.signOut();

    await expect(h.client.verifyMFA(error.mfaChallenge!, '123456')).rejects.toMatchObject({ code: 'invalid_request' });
    expect(h.transport.count(VERIFY)).toBe(1);
  });

  it('verifyMFA without a password sign-in pending, or for another sign-in, is invalid_request', async () => {
    const h = passwordHarness();
    const stranger: GGIDError['mfaChallenge'] = { username: 'bob', enrollmentRequired: false, methods: ['totp'] };

    await expect(h.client.verifyMFA(stranger, '123456')).rejects.toMatchObject({ code: 'invalid_request' });
    expect(h.transport.calls).toHaveLength(0);

    h.transport.respondTo({ urlIncludes: VERIFY }, () => envelope(403, 'MFA required'));
    await rejectCode(h.client.signInWithPassword(CREDENTIALS));
    await expect(h.client.verifyMFA(stranger, '123456')).rejects.toMatchObject({ code: 'invalid_request' });
    await expect(h.client.verifyMFA({ ...stranger, username: 'ada' }, '   ')).rejects.toMatchObject({ code: 'invalid_request', message: /MFA code/ });
    expect(h.transport.count(VERIFY)).toBe(1);
  });
});

describe('signInWithPassword - the outcomes that are not a session', () => {
  it('password_change_required carries the user id; nothing is authorized or stored', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, () => jsonResponse(200, { user_id: 'user-1', must_change_password: true, mfa_required: false }));

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('password_change_required');
    expect(error.userId).toBe('user-1');
    expect(error.status).toBe(200);
    expect(error.userMessage).toMatch(/password must be changed/);
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
    expect(h.store.value).toBeNull();
  });

  it('auth_ticket_rejected: the authorize endpoint answered the login page instead of the code - the ticket was not honoured; nothing is exchanged', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, () => textResponse(200, '<!DOCTYPE html><title>Sign in</title>'));

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('auth_ticket_rejected');
    expect(h.transport.count(VERIFY)).toBe(1);
    expect(h.transport.callsTo('/oauth/token')).toHaveLength(0);
    expect(h.webAuth.opened).toHaveLength(0);
    expect(h.store.value).toBeNull();
  });

  it('a wrong password is invalid_credentials with the attempts the server named; no authorize', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, () => jsonResponse(401, { error: 'invalid credentials', remaining_attempts: 3, max_attempts: 5 }));

    const error = await rejectCode(h.client.signInWithPassword({ username: 'ada', password: 'wrong' }));

    expect(error.code).toBe('invalid_credentials');
    expect(error.status).toBe(401);
    expect(error.remainingAttempts).toBe(3);
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
    expect(h.store.value).toBeNull();
  });

  it('an address the account has not verified is email_not_verified', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, () => jsonResponse(403, { error: 'email verification required', code: 'email_verification_required' }));

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('email_not_verified');
    expect(error.status).toBe(403);
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
  });

  it('a locked account is account_locked with retryAfterSeconds from the body', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, () =>
      jsonResponse(423, { error: 'account locked', locked: true, retry_after: 1800, recovery: "Use 'Forgot Password' or contact your administrator." }),
    );

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('account_locked');
    expect(error.status).toBe(423);
    expect(error.retryAfterSeconds).toBe(1800);
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
  });

  it('200 without a ticket (the service could not mint one) is server_error, not a sign-in', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: VERIFY }, () => jsonResponse(200, { user_id: 'user-1', tenant_id: DEFAULT_TENANT_ID, mfa_required: false }));

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('server_error');
    expect(error.status).toBe(200);
    expect(h.transport.callsTo(AUTHORIZE)).toHaveLength(0);
  });

  it('a code refused at the token endpoint is auth_ticket_rejected, as for every sign-in', async () => {
    const h = passwordHarness();
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, authorizedApi);
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(400, { error: 'invalid_grant', error_description: 'authorization code is invalid' }));

    const error = await rejectCode(h.client.signInWithPassword(CREDENTIALS));

    expect(error.code).toBe('auth_ticket_rejected');
    expect(h.store.value).toBeNull();
  });
});

describe('signInWithPassword - the password stays in memory', () => {
  it('never reaches the store, an error, or any request but verify', async () => {
    const secret = 'hunter2-not-a-real-password';
    const saved: GGIDSession[] = [];
    const memory = createMemoryStore();
    const store: GGIDSessionStore = {
      load: () => memory.load(),
      save: (session) => {
        saved.push(session);
        memory.save(session);
      },
      clear: () => memory.clear(),
    };
    const h = makeHarness({ config: API, deps: { store } });
    h.transport.respondTo({ urlIncludes: VERIFY }, mfaThenTicket);
    h.transport.respondTo({ urlIncludes: AUTHORIZE }, authorizedApi);
    h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));

    const error = await rejectCode(h.client.signInWithPassword({ username: 'ada', password: secret }));
    expect(error.code).toBe('mfa_required');
    // The error - every field, the challenge included - and the store know nothing of it.
    expect(JSON.stringify(error)).not.toContain(secret);
    expect(JSON.stringify(error.mfaChallenge)).not.toContain(secret);
    expect(saved).toHaveLength(0);

    const session = await h.client.verifyMFA(error.mfaChallenge!, '123456');
    expect(session.accessToken).toBe('access-1');
    expect(saved).toEqual([session]);
    expect(JSON.stringify(saved[0])).not.toContain(secret);

    // Across every request the SDK made, the password is in the two verify bodies - and nowhere else.
    const requests = h.transport.calls.map(
      (call) => `${call.method} ${call.url} ${typeof call.body === 'string' ? call.body : JSON.stringify(call.body ?? '')} ${JSON.stringify(call.headers ?? {})}`,
    );
    expect(requests).toHaveLength(4);
    expect(requests.filter((entry) => entry.includes(secret))).toHaveLength(2);
    expect(h.transport.callsTo(VERIFY).every((call) => String(call.body).includes(secret))).toBe(true);
    expect(h.transport.callsTo(AUTHORIZE)[0].url).not.toContain(secret);
  });
});
