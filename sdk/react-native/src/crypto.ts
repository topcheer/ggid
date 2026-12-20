/**
 * `GGIDCrypto` implementations. SHA-256 is the plain implementation in
 * `sha256.ts` (no dependency, works on Hermes); base64url is the pure
 * implementation in `base64url.ts`. Random bytes are the platform's: the
 * caller supplies them.
 */

import { sha256 } from './sha256';
import { base64urlToBytes, bytesToBase64url, utf8Decode } from './base64url';
import { GGIDCrypto } from './types';
import { GGIDError } from './errors';

/** SHA-256 of bytes. */
export function sha256Bytes(input: Uint8Array): Uint8Array {
  return sha256(input);
}

/** Build a `GGIDCrypto` around a secure random source. */
export function createCrypto(randomBytes: (count: number) => Uint8Array): GGIDCrypto {
  return {
    randomBytes,
    sha256: sha256Bytes,
    base64url: bytesToBase64url,
    base64urlToString: (value) => utf8Decode(base64urlToBytes(value)),
  };
}

type WebCryptoLike = { getRandomValues?: (array: Uint8Array) => Uint8Array };

function webCryptoRandom(): ((count: number) => Uint8Array) | undefined {
  const cryptoObject = (globalThis as { crypto?: WebCryptoLike }).crypto;
  const getRandomValues = cryptoObject?.getRandomValues;
  if (typeof getRandomValues === 'function') {
    return (count) => getRandomValues.call(cryptoObject, new Uint8Array(count));
  }
  return undefined;
}

/**
 * The React Native default: `globalThis.crypto.getRandomValues`, which Hermes
 * has once the app imported `react-native-get-random-values` (once, at the top of
 * its entry file). The SDK does not load the polyfill itself - Metro resolves
 * every literal `require` at bundle time. Without a source it is a clear
 * `invalid_configuration` - never `Math.random`.
 */
export function createDefaultCrypto(): GGIDCrypto {
  const webcrypto = webCryptoRandom();
  if (webcrypto) return createCrypto(webcrypto);
  return createCrypto(() => {
    throw new GGIDError(
      'invalid_configuration',
      'No secure random source on this runtime. Import react-native-get-random-values once before signing in, or pass deps.crypto with randomBytes.',
    );
  });
}
