/**
 * The platform's "Sign in with Apple" sheet through
 * `@invertase/react-native-apple-authentication` (`AppleNativeAuthorizationSession`).
 *
 * `requestedScopes = [FULL_NAME, EMAIL]`: the name comes with the first
 * authorization only; the address is asked for as well because the sheet
 * shows it as one consent, but the SDK sends neither - the identity is what
 * Apple answers the service with.
 *
 * The library's iOS API is `appleAuth.performRequest(options)` (v2.0 and
 * later; `requestAsync` before that). Both take the operation and the scopes
 * as the library's own constants - integers since v2 - and refuse anything
 * else, so the SDK passes exactly those and nothing it guesses: a constant
 * the installed version does not have is left out, and the library's default
 * applies.
 */

import { GGIDError } from '../errors';
import { loadPeer } from '../lazy';
import { GGIDAppleAuthSession, GGIDAppleCredential } from '../types';

type AppleResponse = {
  identityToken?: string | null;
  authorizationCode?: string | null;
  user: string;
  fullName?: { givenName?: string | null; familyName?: string | null } | null;
  email?: string | null;
};

type AppleRequestOptions = {
  requestedOperation?: number | string;
  requestedScopes?: Array<number | string>;
};

type AppleAuthLike = {
  appleAuth: {
    AppleAuthError?: { CANCELED?: string; UNKNOWN?: string };
    Operation?: { LOGIN?: number | string };
    Scope?: { FULL_NAME?: number | string; EMAIL?: number | string };
    /** v2: `false` when the native module is not in the app (the library is installed, its pod is not). */
    isSupported?: boolean;
    isSupportedAsync?: () => Promise<boolean>;
    requestAsync?: (options: AppleRequestOptions) => Promise<AppleResponse>;
    performRequest?: (options: AppleRequestOptions) => Promise<AppleResponse>;
  };
};

/**
 * The `appleAuth` object of the loaded module. Metro hands a module over as `{ default, ...named }`
 * when it has a default export, and `loadPeer` already unwrapped that default - which, for this
 * library, is the `appleAuth` object itself. So the object is either the named export or the module
 * as unwrapped; anything else means the library is not what the SDK expects.
 */
export function appleAuthOf(mod: unknown): AppleAuthLike['appleAuth'] | undefined {
  const loaded = mod as (Partial<AppleAuthLike['appleAuth']> & { appleAuth?: AppleAuthLike['appleAuth'] }) | null | undefined;
  if (!loaded || typeof loaded !== 'object') return undefined;
  if (loaded.appleAuth) return loaded.appleAuth;
  return typeof loaded.performRequest === 'function' || typeof loaded.requestAsync === 'function' ? (loaded as AppleAuthLike['appleAuth']) : undefined;
}

function appleAuth(): AppleAuthLike['appleAuth'] | undefined {
  return appleAuthOf(loadPeer('@invertase/react-native-apple-authentication'));
}

function isCancel(error: unknown, AppleAuthError: { CANCELED?: string; UNKNOWN?: string } | undefined): boolean {
  const code = (error as { code?: string })?.code;
  return code === AppleAuthError?.CANCELED || code === '1001';
}

/**
 * The sheet over a loaded `appleAuth` object. Exported for the tests, so
 * they can hand in the shape of a specific library version.
 */
export function appleAuthSessionFor(auth: AppleAuthLike['appleAuth']): GGIDAppleAuthSession {
  return {
    async requestCredential(): Promise<GGIDAppleCredential | null> {
      try {
        if (auth.isSupported === false) {
          throw new GGIDError('apple_sign_in_unavailable', 'Sign in with Apple is not supported on this device.');
        }
        if (typeof auth.isSupportedAsync === 'function' && !(await auth.isSupportedAsync())) {
          throw new GGIDError('apple_sign_in_unavailable', 'Sign in with Apple is not supported on this device.');
        }
        const request = auth.performRequest ?? auth.requestAsync;
        if (!request) {
          throw new GGIDError('apple_sign_in_unavailable', 'Update @invertase/react-native-apple-authentication to use Sign in with Apple.');
        }
        const options: AppleRequestOptions = {};
        if (auth.Operation?.LOGIN !== undefined) options.requestedOperation = auth.Operation.LOGIN;
        const scopes = [auth.Scope?.FULL_NAME, auth.Scope?.EMAIL].filter((scope): scope is number | string => scope !== undefined);
        if (scopes.length > 0) options.requestedScopes = scopes;
        const response = await request.call(auth, options);
        const identityToken = response.identityToken ?? undefined;
        const authorizationCode = response.authorizationCode ?? undefined;
        if (!identityToken && !authorizationCode) {
          throw new GGIDError('apple_sign_in_unavailable', 'The sheet returned no credential.');
        }
        const credential: GGIDAppleCredential = {
          identityToken: identityToken ?? '',
          user: response.user,
        };
        if (authorizationCode) credential.authorizationCode = authorizationCode;
        if (response.fullName && (response.fullName.givenName || response.fullName.familyName)) credential.fullName = response.fullName;
        if (response.email) credential.email = response.email;
        return credential;
      } catch (error) {
        if (isGGIDErrorCode(error)) throw error;
        if (isCancel(error, auth.AppleAuthError)) return null;
        throw new GGIDError('apple_sign_in_unavailable', 'The Sign in with Apple sheet could not be shown.', { cause: error });
      }
    },
  };
}

/**
 * The sheet, or a sheet that refuses with the library's name where it is not installed (an
 * Android-only app never loads it; the refusal names what to install).
 */
export function createAppleAuthSession(): GGIDAppleAuthSession {
  const auth = appleAuth();
  if (!auth) {
    return {
      async requestCredential(): Promise<GGIDAppleCredential | null> {
        throw new GGIDError('apple_sign_in_unavailable', 'Install @invertase/react-native-apple-authentication to use Sign in with Apple.');
      },
    };
  }
  return appleAuthSessionFor(auth);
}

function isGGIDErrorCode(error: unknown): error is GGIDError {
  return error instanceof GGIDError;
}
