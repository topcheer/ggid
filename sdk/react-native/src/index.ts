/**
 * `@ggid/react-native` - GGID sign-in SDK for bare React Native.
 *
 *   import { GGIDClient } from '@ggid/react-native';
 *
 *   const ggid = new GGIDClient({
 *     clientId: '<oauth-client-id>',
 *     redirectUri: 'gg.ai.chat:/oauth/callback',
 *   });
 *
 *   const session = await ggid.hostedSignIn();        // null when dismissed
 *   const idToken = await ggid.getIdToken();          // for your backend's token exchange
 *   const profile = await ggid.userProfile();
 *   await ggid.signOut();
 */

export {
  DEFAULT_ENDPOINTS,
  DEFAULT_ISSUER,
  DEFAULT_SCOPES,
  DEFAULT_TENANT_ID,
  REFRESH_SKEW_SECONDS,
  SDK_VERSION,
  USER_AGENT,
  DEFAULT_FETCH_TIMEOUT_MS,
  DEFAULT_REFRESH_TIMEOUT_MS,
  SIGN_OUT_WAIT_CEILING_MS,
} from './types';
export type {
  GGIDAccountChoice,
  GGIDAccountChoiceAction,
  GGIDAccountChoiceMode,
  GGIDAuthorizeRedirect,
  GGIDAbortSignal,
  GGIDAppleCredential,
  GGIDClientDeps,
  GGIDConfig,
  GGIDConsentRequest,
  GGIDEndpoints,
  GGIDMFAChallenge,
  GGIDPasswordCredentials,
  GGIDHttpRequest,
  GGIDHttpResponse,
  GGIDSocialConnector,
  GGIDSession,
  GGIDSessionStore,
  GGIDSignOutReport,
  GGIDTokenResponse,
  GGIDTransport,
  GGIDUserProfile,
  GGIDWebAuthSession,
  GGIDCrypto,
  ResolvedGGIDConfig,
} from './types';

export { GGIDError, isGGIDError, asNetworkError } from './errors';
export type { GGIDErrorCode, GGIDErrorDetails } from './errors';

export {
  GGIDClient,
  appleNativeUnavailable,
  parseAuthorizeResponse,
  parseTokenResponse,
  commonError,
  errorInfo,
  headerOf,
  parseVerifyResponse,
  provisionError,
  retryAfterSeconds,
  absoluteUrl,
} from './client';
export type { APIErrorInfo, AuthorizeOutcome, VerifyOutcome } from './client';

export { resolveConfig, validateConfig, deriveRedirectScheme, schemeOf, parseUrl, scopeString, nonEmpty, normaliseCallback, isCallbackFor } from './config';
export { generateVerifier, challengeFor, generateState, generateNonce, createAttempt, VERIFIER_PATTERN } from './pkce';
export type { SignInAttempt } from './pkce';
export { encodeForm, formEscape, formDecode, parseForm, parseQuery, parseFragment } from './form';
export { decodeJwt, decodeIdTokenClaims, idTokenExpiresAtMs } from './jwt';
export type { JwtParts, IDTokenClaims } from './jwt';
export { bytesToBase64url, base64urlToBytes, base64urlToString, utf8Encode, utf8Decode } from './base64url';
export { SingleFlight } from './singleFlight';
export { createCrypto, createDefaultCrypto, sha256Bytes } from './crypto';

export {
  createAppleAuthSession,
  createFetchTransport,
  createKeychainStore,
  createMemoryStore,
  createNodeCrypto,
  createWebAuthSession,
  redirectTarget,
  hasKeychain,
  keychainAccount,
  KEYCHAIN_SERVICE,
} from './adapters';
export type { InAppBrowserAuthOptions, InAppBrowserAuthResult, InAppBrowserLike, LinkingLike, WebAuthSessionOptions } from './adapters';

export { useGGIDAuth } from './react';
export type { GGIDAuth, GGIDAuthActions, GGIDAuthState } from './react';
