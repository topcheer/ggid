/**
 * Optional in-memory session store: tests, and the fallback when
 * `react-native-keychain` is not installed (sessions then last for the
 * process only - the SDK warns once).
 */

import { GGIDSession, GGIDSessionStore } from '../types';

export function createMemoryStore(initial?: GGIDSession | null): GGIDSessionStore & { readonly value: GGIDSession | null } {
  let session: GGIDSession | null = initial ?? null;
  return {
    get value(): GGIDSession | null {
      return session;
    },
    load(): GGIDSession | null {
      return session;
    },
    save(next: GGIDSession): void {
      session = next;
    },
    clear(): void {
      session = null;
    },
  };
}
