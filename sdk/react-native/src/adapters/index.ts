/**
 * Default adapters of `GGIDClient`. Every native peer is optional and
 * required lazily, so an app bundles only what it installed.
 */

import { createKeychainStore, hasKeychain } from './keychainStore';
import { createMemoryStore } from './memoryStore';
import { GGIDSessionStore, ResolvedGGIDConfig } from '../types';

export { createAppleAuthSession } from './appleAuthSession';
export { createFetchTransport } from './fetchTransport';
export { createKeychainStore, hasKeychain, keychainAccount, KEYCHAIN_SERVICE } from './keychainStore';
export { createMemoryStore } from './memoryStore';
export { createWebAuthSession, redirectTarget } from './webAuthSession';
export type { InAppBrowserAuthOptions, InAppBrowserAuthResult, InAppBrowserLike, LinkingLike, WebAuthSessionOptions } from './webAuthSession';
export { createNodeCrypto } from './nodeCrypto';

let warnedAboutMemoryStore = false;

/**
 * Keychain when `react-native-keychain` is installed; otherwise an in-memory
 * store (sessions last for the process) and a warning, once.
 */
export function createDefaultStore(config: ResolvedGGIDConfig): GGIDSessionStore {
  if (hasKeychain()) return createKeychainStore(config.clientId, config.tenantId);
  const warn = (globalThis as { console?: { warn?: (message: string) => void } }).console?.warn;
  if (!warnedAboutMemoryStore && typeof warn === 'function') {
    warnedAboutMemoryStore = true;
    warn('[ggid] react-native-keychain is not installed: the session is kept in memory and is lost when the app restarts.');
  }
  return createMemoryStore();
}
