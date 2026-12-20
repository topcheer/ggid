/**
 * The platform's "Sign in with Apple" sheet through
 * `@invertase/react-native-apple-authentication` (`AppleNativeAuthorizationSession`).
 *
 * `requestedScopes = [FULL_NAME, EMAIL]`: the name comes with the first
 * authorization only; the address is asked for as well because the sheet
 * shows it as one consent, but the SDK sends neither - the identity is what
 * Apple answers the service with.
 */

import { GGIDError } from '../errors';
import { lazyRequire } from '../lazy';
import { GGIDAppleAuthSession, GGIDAppleCredential } from '../types';

type AppleAuthLike = {
  appleAuth: {
    AppleAuthError?: { CANCELED?: string; UNKNOWN?: string };
    Operation?: { LOGIN?: string };
    Scope?: { FULL_NAME?: string; EMAIL?: string };
    isSupportedAsync?: () => Promise<boolean>;
    requestAsync(options: { requestedOperation?: string; requestedScopes?: string[] }): Promise<{
      identityToken?: string | null;
      authorizationCode?: string | null;
      user: string;
      fullName?: { givenName?: string | null; familyName?: string | null } | null;
      email?: string | null;
    }>;
  };
};

function appleAuth(): AppleAuthLike['appleAuth'] | undefined {
  return lazyRequire<AppleAuthLike>('@invertase/react-native-apple-authentication')?.appleAuth;
}

function isCancel(error: unknown, AppleAuthError: { CANCELED?: string; UNKNOWN?: string } | undefined): boolean {
  const code = (error as { code?: string })?.code;
  return code === AppleAuthError?.CANCELED || code === '1001';
}

/**
 * The sheet, or `undefined` where the library is not installed. The module is
 * required on first use, so an Android-only app never loads it.
 */
export function createAppleAuthSession(): GGIDAppleAuthSession | undefined {
  return {
    async requestCredential(): Promise<GGIDAppleCredential | null> {
      const auth = appleAuth();
      if (!auth) {
        throw new GGIDError('apple_sign_in_unavailable', 'Install @invertase/react-native-apple-authentication to use Sign in with Apple.');
      }
      try {
        if (typeof auth.isSupportedAsync === 'function' && !(await auth.isSupportedAsync())) {
          throw new GGIDError('apple_sign_in_unavailable', 'Sign in with Apple is not supported on this device.');
        }
        const response = await auth.requestAsync({
          requestedOperation: auth.Operation?.LOGIN,
          requestedScopes: [auth.Scope?.FULL_NAME ?? 'FULL_NAME', auth.Scope?.EMAIL ?? 'EMAIL'],
        });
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

function isGGIDErrorCode(error: unknown): error is GGIDError {
  return error instanceof GGIDError;
}
