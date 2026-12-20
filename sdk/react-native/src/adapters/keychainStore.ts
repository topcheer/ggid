/**
 * `GGIDSessionStore` backed by `react-native-keychain` (`KeychainSessionStore`).
 *
 * One generic password item holds the JSON-encoded session, with
 * `AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY` so tokens never leave the device
 * through backups. The item is `service = dev.ggid.sdk.rn.session`,
 * `account = "<clientId>.<tenantId>"`, so sessions of several clients or
 * tenants on one device do not collide.
 */

import { GGIDError } from '../errors';
import { lazyRequire } from '../lazy';
import { GGIDSession, GGIDSessionStore } from '../types';

export const KEYCHAIN_SERVICE = 'dev.ggid.sdk.rn.session';

type KeychainLike = {
  ACCESSIBLE?: { AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY?: string };
  getGenericPassword(query: Record<string, unknown>): Promise<false | { password?: string | null }>;
  setGenericPassword(account: string, password: string, query: Record<string, unknown>): Promise<unknown>;
  resetGenericPassword(query: Record<string, unknown>): Promise<boolean>;
};

function keychain(): KeychainLike | undefined {
  return lazyRequire<KeychainLike>('react-native-keychain');
}

export function hasKeychain(): boolean {
  return keychain() !== undefined;
}

/** Account name that separates sessions per client and tenant (`KeychainSessionStore.init`). */
export function keychainAccount(clientId: string, tenantId: string): string {
  return `${clientId}.${tenantId}`;
}

function storageUnavailable(): GGIDError {
  return new GGIDError(
    'storage_error',
    'react-native-keychain is not installed. Install it, or pass deps.store with a GGIDSessionStore.',
  );
}

export function createKeychainStore(clientId: string, tenantId: string, accessGroup?: string): GGIDSessionStore {
  const account = keychainAccount(clientId, tenantId);
  const baseQuery = (): Record<string, unknown> => ({ service: KEYCHAIN_SERVICE, account, ...(accessGroup ? { accessGroup } : {}) });
  const accessible = (): string | undefined => keychain()?.ACCESSIBLE?.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY;

  async function load(): Promise<GGIDSession | null> {
    const kc = keychain();
    if (!kc) throw storageUnavailable();
    try {
      const result = await kc.getGenericPassword(baseQuery());
      if (!result || typeof result !== 'object' || !result.password) return null;
      const session = JSON.parse(result.password) as GGIDSession;
      if (!session || typeof session.accessToken !== 'string') {
        // Unreadable leftovers would keep the app signed out forever.
        await clear();
        return null;
      }
      return session;
    } catch (error) {
      if (error instanceof GGIDError) throw error;
      throw new GGIDError('storage_error', 'The Keychain could not be read.', { cause: error });
    }
  }

  async function save(session: GGIDSession): Promise<void> {
    const kc = keychain();
    if (!kc) throw storageUnavailable();
    try {
      const query = baseQuery();
      const level = accessible();
      if (level) query.accessible = level;
      await kc.setGenericPassword(account, JSON.stringify(session), query);
    } catch (error) {
      throw new GGIDError('storage_error', 'The Keychain could not be written.', { cause: error });
    }
  }

  async function clear(): Promise<void> {
    const kc = keychain();
    if (!kc) throw storageUnavailable();
    try {
      await kc.resetGenericPassword(baseQuery());
    } catch (error) {
      throw new GGIDError('storage_error', 'The Keychain could not be cleared.', { cause: error });
    }
  }

  return { load, save, clear };
}
