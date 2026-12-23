import { GGIDError } from '../src/errors';
import { createNodeCrypto } from '../src/adapters/nodeCrypto';
import { createAttempt, SignInAttempt } from '../src/pkce';
import { GGIDAccountChoice } from '../src/types';
import { REDIRECT_URI, callbackFor, formOf, jsonResponse, makeHarness, tokenResponse } from './helpers';

const PROVISION = '/api/v1/auth/social/provision';
const crypto = createNodeCrypto();

function pendingChoice(overrides: Partial<GGIDAccountChoice> = {}): GGIDAccountChoice {
  const attempt: SignInAttempt = createAttempt(crypto, REDIRECT_URI, 'apple');
  return { state: 'choice-1', email: 'ada@example.com', expiresIn: 300, attempt, ...overrides };
}

/** A harness whose provision endpoint answers `answer`; the browser session completes the redirect echoing the choice's attempt state. */
function bindHarness(choice: GGIDAccountChoice, answer: ReturnType<typeof jsonResponse>) {
  const h = makeHarness({ answers: [(url) => callbackFor(url, 'apple-code', { state: choice.attempt?.state ?? '' })] });
  h.transport.respondTo({ urlIncludes: PROVISION }, () => answer);
  h.transport.respondTo({ urlIncludes: '/oauth/token' }, () => jsonResponse(200, tokenResponse()));
  return h;
}

async function rejectCode(promise: Promise<unknown>): Promise<GGIDError> {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  );
  expect(error).toBeInstanceOf(GGIDError);
  return error as GGIDError;
}

describe('resolveAccountChoice: bind', () => {
  it('sends mfa_code (the field the server reads) for mfaCode, mfa_code, and both - never mfaCode', async () => {
    for (const action of [
      { action: 'bind' as const, username: 'ada', password: 'secret', mfaCode: '123456' },
      { action: 'bind' as const, username: 'ada', password: 'secret', mfa_code: '123456' },
      { action: 'bind' as const, username: 'ada', password: 'secret', mfaCode: '000000', mfa_code: '123456' },
    ]) {
      const choice = pendingChoice();
      const h = bindHarness(choice, jsonResponse(200, { redirect: '/oauth/authorize?auth_ticket=t1' }));
      await h.client.resolveAccountChoice(choice, action);
      const body = JSON.parse(h.transport.callsTo(PROVISION)[0].body as string);
      expect(body).toEqual({ state: 'choice-1', action: 'bind', username: 'ada', password: 'secret', mfa_code: '123456' });
    }
  });

  it('leaves the MFA field out when no code was given, and a create body is exactly {state, action}', async () => {
    const choice1 = pendingChoice();
    const h = bindHarness(choice1, jsonResponse(200, { redirect: '/oauth/authorize?auth_ticket=t1' }));
    await h.client.resolveAccountChoice(choice1, { action: 'bind', username: 'ada', password: 'secret' });
    expect(JSON.parse(h.transport.callsTo(PROVISION)[0].body as string)).toEqual({ state: 'choice-1', action: 'bind', username: 'ada', password: 'secret' });

    const choice2 = pendingChoice();
    const h2 = bindHarness(choice2, jsonResponse(200, { redirect: '/oauth/authorize?auth_ticket=t1' }));
    await h2.client.resolveAccountChoice(choice2, { action: 'create' });
    expect(JSON.parse(h2.transport.callsTo(PROVISION)[0].body as string)).toEqual({ state: 'choice-1', action: 'create' });
  });

  it('follows the redirect a successful bind answers with and exchanges the code bound to the attempt', async () => {
    const choice = pendingChoice();
    const h = bindHarness(choice, jsonResponse(200, { redirect: '/oauth/authorize?auth_ticket=ticket-7' }));
    const session = await h.client.resolveAccountChoice(choice, { action: 'bind', username: 'ada', password: 'secret', mfaCode: '123456' });
    expect(h.webAuth.opened[0].url).toBe('https://auth.ggid.dev/oauth/authorize?auth_ticket=ticket-7');
    expect(h.webAuth.opened[0].redirectUri).toBe(REDIRECT_URI);
    expect(formOf(h.transport.callsTo('/oauth/token')[0])).toMatchObject({ grant_type: 'authorization_code', code: 'apple-code' });
    expect(session.accessToken).toBe('access-1');
  });
});

describe('resolveAccountChoice: the provision endpoint answers its own error_code, one GGIDError.code each', () => {
  const cases: Array<[string, number, string, Record<string, unknown>]> = [
    ['email_taken', 409, 'email_taken', { error: 'an account with this email already exists', error_code: 'email_taken' }],
    ['invalid_credentials', 401, 'invalid_credentials', { error: 'invalid credentials', error_code: 'invalid_credentials' }],
    ['account_locked', 423, 'account_locked', { error: 'account locked', error_code: 'account_locked' }],
    ['email_not_verified', 403, 'email_not_verified', { error: 'email verification required', error_code: 'email_not_verified' }],
    ['invalid_mfa', 401, 'invalid_mfa', { error: 'invalid MFA code', error_code: 'invalid_mfa' }],
    ['already_linked', 409, 'social_sign_in_failed', { error: 'this sign-in identity is already linked to another account', error_code: 'already_linked' }],
    ['password_not_set', 400, 'password_not_set', { error: 'this account has no password', error_code: 'password_not_set' }],
    ['invalid_state', 400, 'invalid_state', { error: 'invalid or expired state', error_code: 'invalid_state' }],
  ];

  it.each(cases)('%s (HTTP %i) -> %s, with status and the pending choice', async (_name, status, code, body) => {
    const choice = pendingChoice();
    const h = bindHarness(choice, jsonResponse(status, body));
    const error = await rejectCode(h.client.resolveAccountChoice(choice, { action: 'bind', username: 'ada', password: 'wrong' }));
    expect(error.code).toBe(code);
    expect(error.status).toBe(status);
    expect(error.accountChoice).toBe(choice);
    expect(error.userMessage).not.toBe('');
    if (code === 'social_sign_in_failed') expect(error.cause).toBe('already_linked');
    expect(h.webAuth.opened).toHaveLength(0);
  });

  it('a bind that needs MFA (403 + mfa_required) is mfa_required carrying the choice to settle again', async () => {
    const choice = pendingChoice();
    const h = bindHarness(choice, jsonResponse(403, { error: 'MFA required', error_code: 'mfa_required', mfa_required: true }));
    const error = await rejectCode(h.client.resolveAccountChoice(choice, { action: 'bind', username: 'ada', password: 'secret' }));
    expect(error).toMatchObject({ code: 'mfa_required', status: 403, accountChoice: choice, cause: choice });
    expect(h.webAuth.opened).toHaveLength(0);

    // The app asks for the code and settles the same choice again - now with mfa_code.
    h.transport.respondTo({ urlIncludes: PROVISION }, () => jsonResponse(200, { redirect: '/oauth/authorize?auth_ticket=t2' }));
    await h.client.resolveAccountChoice(error.accountChoice as GGIDAccountChoice, { action: 'bind', username: 'ada', password: 'secret', mfaCode: '654321' });
    expect(JSON.parse(h.transport.callsTo(PROVISION)[1].body as string)).toMatchObject({ state: 'choice-1', mfa_code: '654321' });
  });

  it('429 is rate_limited with Retry-After and 5xx is server_error, before any code is read', async () => {
    const choiceA = pendingChoice();
    const h = bindHarness(choiceA, jsonResponse(429, { error: 'too many login attempts', error_code: 'rate_limited' }, { 'Retry-After': '30' }));
    expect(await rejectCode(h.client.resolveAccountChoice(choiceA, { action: 'bind', username: 'ada', password: 'x' }))).toMatchObject({ code: 'rate_limited', status: 429, retryAfterSeconds: 30 });
    const choiceB = pendingChoice();
    const h2 = bindHarness(choiceB, jsonResponse(500, { error: 'failed to verify credentials', error_code: 'server_error' }));
    expect(await rejectCode(h2.client.resolveAccountChoice(choiceB, { action: 'bind', username: 'ada', password: 'x' }))).toMatchObject({ code: 'server_error', status: 500 });
  });

  it('a refusal without a stable code is invalid_state on 400/404 (choice expired) and invalid_request otherwise', async () => {
    const choiceA = pendingChoice();
    const h = bindHarness(choiceA, jsonResponse(404, { error: 'gone' }));
    expect((await rejectCode(h.client.resolveAccountChoice(choiceA, { action: 'bind', username: 'ada', password: 'x' }))).code).toBe('invalid_state');
    const choiceB = pendingChoice();
    const h2 = bindHarness(choiceB, jsonResponse(418, { error: 'teapot' }));
    const error = await rejectCode(h2.client.resolveAccountChoice(choiceB, { action: 'bind', username: 'ada', password: 'x' }));
    expect(error).toMatchObject({ code: 'invalid_request', status: 418, message: 'teapot' });
  });
});
