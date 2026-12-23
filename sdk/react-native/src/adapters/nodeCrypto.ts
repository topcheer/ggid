/**
 * The runtime's `globalThis.crypto` (webcrypto) as the `GGIDCrypto` random source - for
 * tests, scripts and Node-side use of the SDK's pure parts. Node 20+ has it globally;
 * the SDK does not `require('crypto')`, which Metro could not resolve.
 */

import { createCrypto } from '../crypto';
import { GGIDCrypto } from '../types';

type RandomSource = { getRandomValues: (array: Uint8Array) => Uint8Array };

export function createNodeCrypto(): GGIDCrypto {
  const source = (globalThis as { crypto?: RandomSource }).crypto;
  if (!source?.getRandomValues) throw new Error('No webcrypto available in this runtime (Node 20+ has globalThis.crypto).');
  return createCrypto((count) => source.getRandomValues(new Uint8Array(count)));
}
