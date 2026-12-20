/**
 * The SDK's native peers, loaded through literal `require` calls.
 *
 * Metro (React Native's bundler) resolves every literal `require` while it
 * bundles, so an app that uses the default adapters has to install the peers
 * (they are the package's `peerDependencies`). The `try` keeps Node and jest
 * consumers working without them: a missing module is `undefined` here and a
 * `*_unavailable` / `storage_error` above.
 */

export type NativePeer =
  | 'react-native'
  | 'react-native-keychain'
  | 'react-native-inappbrowser-reborn'
  | '@invertase/react-native-apple-authentication';

// `require` exists in CommonJS output (Metro, Jest, Node); it is not in the ES lib typings.
declare const require: ((id: string) => unknown) | undefined;

/** The module's `default` export when it has one, else the module itself. */
export function unwrapDefault<T>(mod: unknown): T | undefined {
  if (mod && typeof mod === 'object' && 'default' in (mod as { default?: unknown })) {
    return ((mod as { default?: unknown }).default ?? mod) as T;
  }
  return mod as T;
}

/** A native peer, or `undefined` when it is not installed. `id` must be one of the literal names above. */
export function loadPeer<T = unknown>(id: NativePeer): T | undefined {
  if (typeof require !== 'function') return undefined;
  try {
    switch (id) {
      case 'react-native':
        return unwrapDefault<T>(require('react-native'));
      case 'react-native-keychain':
        return unwrapDefault<T>(require('react-native-keychain'));
      case 'react-native-inappbrowser-reborn':
        return unwrapDefault<T>(require('react-native-inappbrowser-reborn'));
      case '@invertase/react-native-apple-authentication':
        return unwrapDefault<T>(require('@invertase/react-native-apple-authentication'));
      default:
        return undefined;
    }
  } catch {
    // Module not installed: callers treat `undefined` as "feature unavailable".
    return undefined;
  }
}
