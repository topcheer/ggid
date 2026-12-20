/**
 * Node `webcrypto` as the `GGIDCrypto` random source - for tests, scripts and
 * server-side rendering of the SDK's pure parts. Not bundled for React Native.
 */

import { createCrypto } from '../crypto';
import { lazyRequire } from '../lazy';
import { GGIDCrypto } from '../types';

type WebCryptoLike = { webcrypto?: { getRandomValues: (array: Uint8Array) => Uint8Array } };

export function createNodeCrypto(): GGIDCrypto {
  const nodeCrypto = lazyRequire<WebCryptoLike>('crypto');
  const source = nodeCrypto?.webcrypto ?? (globalThis as { crypto?: { getRandomValues: (array: Uint8Array) => Uint8Array } }).crypto;
  if (!source?.getRandomValues) throw new Error('No webcrypto available in this Node build.');
  return createCrypto((count) => source.getRandomValues(new Uint8Array(count)));
}
