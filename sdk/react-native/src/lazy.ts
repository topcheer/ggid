/**
 * Lazy `require` for optional native peers. Metro resolves the call only when
 * it runs, so an app that did not install `react-native-keychain` or
 * `react-native-app-auth` still bundles and runs; the missing module surfaces
 * as `undefined` here and as a `*_unavailable` / `storage_error` error above.
 */

// `require` exists in CommonJS output (Metro, Jest, Node); it is not in the ES lib typings.
declare const require: ((id: string) => unknown) | undefined;

export function lazyRequire<T = unknown>(id: string): T | undefined {
  if (typeof require !== 'function') return undefined;
  try {
    const mod = require(id) as T | { default: T };
    if (mod && typeof mod === 'object' && 'default' in (mod as { default?: T })) {
      return (mod as { default: T }).default ?? (mod as T);
    }
    return mod as T;
  } catch {
    // Module not installed: callers treat `undefined` as "feature unavailable".
    return undefined;
  }
}
