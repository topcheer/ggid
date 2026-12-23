/**
 * The Sign in with Apple sheet over the shape `@invertase/react-native-apple-authentication`
 * really has. The v2.5.x fake below copies the library's own `performRequest` checks
 * (integer operation, array of scopes, no other keys): the SDK used to call a method that
 * no longer exists (`requestAsync`), and every sheet on iOS refused with
 * `apple_sign_in_unavailable` while nothing on the native side ever ran.
 */

import { GGIDError } from '../src/errors';
import { appleAuthOf, appleAuthSessionFor, createAppleAuthSession } from '../src/adapters/appleAuthSession';

type Options = Record<string, unknown>;

/** What v2.5.1 exports: `performRequest`, integer constants, `isSupported` from the native module. */
function appleAuth251(behaviour: { answer?: unknown; reject?: { code: string; message: string }; isSupported?: boolean } = {}) {
  const calls: Options[] = [];
  return {
    calls,
    appleAuth: {
      Error: { UNKNOWN: '1000', CANCELED: '1001', INVALID_RESPONSE: '1002', NOT_HANDLED: '1003', FAILED: '1004' },
      Operation: { LOGIN: 1, LOGOUT: 2 },
      Scope: { EMAIL: 0, FULL_NAME: 1 },
      State: { REVOKED: 'REVOKED' },
      isSupported: behaviour.isSupported ?? true,
      getCredentialStateForUser: async () => 'AUTHORIZED',
      onCredentialRevoked: () => undefined,
      performRequest: async (requestOptions: Options = { nonceEnabled: true, requestedOperation: 0, requestedScopes: [] }) => {
        calls.push(requestOptions);
        // The library's own validation, copied.
        const { requestedScopes, requestedOperation, user, nonce, nonceEnabled, state, ...rest } = requestOptions;
        if (typeof nonceEnabled !== 'undefined' && typeof nonceEnabled !== 'boolean') throw new Error("'nonceEnabled' must be a boolean value if provided.");
        if (typeof requestedOperation !== 'undefined' && !Number.isInteger(requestedOperation)) throw new Error("'requestedOperation' must be a value of AppleAuthRequestOperation.");
        if (typeof requestedScopes !== 'undefined' && !Array.isArray(requestedScopes)) throw new Error("'requestedScopes' must be an array value if provided.");
        if (Object.keys(rest).length) throw new Error(`Invalid params found...${Object.keys(rest).join(', ')}`);
        void user;
        void nonce;
        void state;
        if (behaviour.reject) {
          const error = new Error(behaviour.reject.message) as Error & { code: string };
          error.code = behaviour.reject.code;
          throw error;
        }
        return behaviour.answer;
      },
    },
  };
}

const credential = {
  identityToken: 'identity.jwt',
  authorizationCode: 'apple-auth-code',
  user: '001234.abc',
  fullName: { givenName: 'Ada', familyName: 'Lovelace' },
  email: 'ada@example.com',
};

describe('the Sign in with Apple sheet over @invertase/react-native-apple-authentication', () => {
  it('v2.5.x: goes through performRequest with the library\'s own integer constants, and returns the credential', async () => {
    const lib = appleAuth251({ answer: credential });
    const session = appleAuthSessionFor(lib.appleAuth as never);
    await expect(session.requestCredential()).resolves.toEqual({
      identityToken: 'identity.jwt',
      user: '001234.abc',
      authorizationCode: 'apple-auth-code',
      fullName: { givenName: 'Ada', familyName: 'Lovelace' },
      email: 'ada@example.com',
    });
    expect(lib.calls).toEqual([{ requestedOperation: 1, requestedScopes: [1, 0] }]);
  });

  it('a sheet the reader closed is null, not a failure', async () => {
    const lib = appleAuth251({ reject: { code: '1001', message: 'The user canceled.' } });
    await expect(appleAuthSessionFor(lib.appleAuth as never).requestCredential()).resolves.toBeNull();
  });

  it('a sheet the system refused is apple_sign_in_unavailable, with the native code as the cause', async () => {
    const lib = appleAuth251({ reject: { code: '1000', message: 'Authorization failed' } });
    const refusal = await appleAuthSessionFor(lib.appleAuth as never).requestCredential().catch((error: unknown) => error);
    expect(refusal).toBeInstanceOf(GGIDError);
    expect(refusal).toMatchObject({ code: 'apple_sign_in_unavailable', message: 'The Sign in with Apple sheet could not be shown.' });
    expect((refusal as GGIDError).cause).toMatchObject({ code: '1000', message: 'Authorization failed' });
  });

  it('the library installed without its native module (isSupported false) is said as not supported, before anything is asked', async () => {
    const lib = appleAuth251({ answer: credential, isSupported: false });
    await expect(appleAuthSessionFor(lib.appleAuth as never).requestCredential()).rejects.toMatchObject({ code: 'apple_sign_in_unavailable', message: 'Sign in with Apple is not supported on this device.' });
    expect(lib.calls).toEqual([]);
  });

  it('a sheet that came back with neither an identity token nor a code is refused', async () => {
    const lib = appleAuth251({ answer: { user: '001234.abc' } });
    await expect(appleAuthSessionFor(lib.appleAuth as never).requestCredential()).rejects.toMatchObject({ code: 'apple_sign_in_unavailable', message: 'The sheet returned no credential.' });
  });

  it('the earlier API (requestAsync, string constants) still works', async () => {
    const calls: Options[] = [];
    const appleAuth = {
      Operation: { LOGIN: 'LOGIN' },
      Scope: { FULL_NAME: 'FULL_NAME', EMAIL: 'EMAIL' },
      AppleAuthError: { CANCELED: '1001' },
      requestAsync: async (options: Options) => {
        calls.push(options);
        return { user: '001234.abc', identityToken: 'identity.jwt', authorizationCode: 'apple-auth-code' };
      },
    };
    await expect(appleAuthSessionFor(appleAuth as never).requestCredential()).resolves.toMatchObject({ authorizationCode: 'apple-auth-code' });
    expect(calls).toEqual([{ requestedOperation: 'LOGIN', requestedScopes: ['FULL_NAME', 'EMAIL'] }]);
  });

  it('a constant the installed version lacks is left to the library\'s default, never guessed', async () => {
    const calls: Options[] = [];
    const appleAuth = {
      performRequest: async (options: Options) => {
        calls.push(options);
        return { user: '001234.abc', authorizationCode: 'apple-auth-code' };
      },
    };
    await appleAuthSessionFor(appleAuth as never).requestCredential();
    expect(calls).toEqual([{}]);
  });

  it('the library is found however Metro hands it over: as the named export, or as the unwrapped default (which is the appleAuth object itself)', () => {
    const lib = appleAuth251({ answer: credential });
    // The module as Metro sees it: `{ __esModule, default: appleAuth, appleAuth }`.
    expect(appleAuthOf({ __esModule: true, default: lib.appleAuth, appleAuth: lib.appleAuth })).toBe(lib.appleAuth);
    // What `loadPeer` hands back after unwrapping the default: the appleAuth object itself.
    expect(appleAuthOf(lib.appleAuth)).toBe(lib.appleAuth);
    // The v1 shape (requestAsync only) is recognised the same way.
    expect(appleAuthOf({ requestAsync: async () => credential })).toBeDefined();
    // Not the library, or nothing.
    expect(appleAuthOf({ someOtherModule: true })).toBeUndefined();
    expect(appleAuthOf(undefined)).toBeUndefined();
  });

  it('without the library the sheet refuses by name: nothing is installed, nothing is shown', async () => {
    // The SDK's repository does not install the peer; `loadPeer` answers `undefined` for it.
    await expect(createAppleAuthSession().requestCredential()).rejects.toMatchObject({
      code: 'apple_sign_in_unavailable',
      message: 'Install @invertase/react-native-apple-authentication to use Sign in with Apple.',
    });
  });
});
