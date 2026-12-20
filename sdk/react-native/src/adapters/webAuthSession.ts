/**
 * The browser session of the sign-in flows (`GGIDWebAuthenticationSession`):
 * opens the URL and resolves with the callback URL the browser came back with -
 * or `null` when the person dismissed it.
 *
 * Two optional peers, both required lazily on first use:
 *
 * 1. `react-native-inappbrowser-reborn` (a peer; `index.d.ts` is the ground
 *    truth): `InAppBrowser.openAuth(url, redirectUrl, options)` resolves
 *    `{ type: 'success', url }` when the browser reaches `redirectUrl`, and
 *    `{ type: 'cancel' | 'dismiss' }` otherwise. Android matches the callback by
 *    PREFIX (`url.startsWith(redirectUrl)`), so the FULL registered redirect
 *    URI is passed - never the scheme alone; iOS reads only its scheme
 *    (`ASWebAuthenticationSession.callbackURLScheme`) and hands back whatever
 *    spelling the OS produced (`scheme:/path`, `scheme://path`,
 *    `scheme:///path`), which the client normalises (`normaliseCallback`).
 *    `closeAuth()` runs in `finally`: the result resolves when the redirect
 *    arrives, but iOS sometimes leaves the sheet up.
 * 2. `react-native` `Linking` alone - `openURL` plus the `url` event; cannot
 *    observe dismissal (documented in the README). Used when the in-app browser
 *    is not installed or `isAvailable()` answers false.
 *
 * Without either: `social_sign_in_unavailable`. (`react-native-app-auth` is not
 * a peer and is not supported by this adapter.)
 */

import { GGIDError } from '../errors';
import { isCallbackFor } from '../config';
import { loadPeer } from '../lazy';
import { GGIDWebAuthSession } from '../types';

/** `AuthSessionResult` of the peer: `success` carries the callback URL. */
export type InAppBrowserAuthResult = { type: 'success'; url: string } | { type: 'cancel' | 'dismiss' };

/** The options the SDK passes to `openAuth` (Android: title / URL bar / share; iOS: the dismiss button). */
export interface InAppBrowserAuthOptions {
  showTitle?: boolean;
  enableUrlBarHiding?: boolean;
  enableDefaultShare?: boolean;
  dismissButtonStyle?: 'done' | 'close' | 'cancel';
}

/** Exactly the `InAppBrowser` surface the SDK calls - the shape of `react-native-inappbrowser-reborn` >= 3.7. */
export interface InAppBrowserLike {
  isAvailable(): Promise<boolean>;
  openAuth(url: string, redirectUrl: string, options?: InAppBrowserAuthOptions): Promise<InAppBrowserAuthResult>;
  closeAuth(): void;
}

export interface LinkingLike {
  openURL(url: string): Promise<void>;
  addEventListener(event: 'url', handler: (event: { url: string }) => void): { remove(): void };
}

export interface WebAuthSessionOptions {
  /**
   * The registered redirect URI (`config.redirectUri`), used as `openAuth`'s
   * `redirectUrl`. The second `open()` argument takes precedence; the client
   * always passes it.
   */
  redirectUri?: string;
  /** Injected for tests; `null` means "no in-app browser installed". */
  inAppBrowser?: InAppBrowserLike | null;
  /** Injected for tests; `null` means "no Linking". */
  linking?: LinkingLike | null;
}

const AUTH_OPTIONS: InAppBrowserAuthOptions = {
  showTitle: false,
  enableUrlBarHiding: true,
  enableDefaultShare: false,
  dismissButtonStyle: 'cancel',
};

function unavailable(detail: string): GGIDError {
  return new GGIDError(
    'social_sign_in_unavailable',
    `${detail} Install react-native-inappbrowser-reborn, or pass deps.webAuth with a GGIDWebAuthSession.`,
  );
}

/**
 * `openAuth`'s `redirectUrl`: the full registered redirect URI. A bare scheme
 * (what 0.1.0 passed) is widened to `scheme:/` - iOS would read no scheme from
 * it at all, and Android would match every URL starting with the scheme's text.
 */
export function redirectTarget(redirectUri: string): string {
  const trimmed = redirectUri.trim();
  return /^[A-Za-z][A-Za-z0-9+.\-]*$/.test(trimmed) ? `${trimmed}:/` : trimmed;
}

function loadInAppBrowser(options: WebAuthSessionOptions): InAppBrowserLike | undefined {
  if (options.inAppBrowser !== undefined) return options.inAppBrowser ?? undefined;
  return loadPeer<InAppBrowserLike>('react-native-inappbrowser-reborn');
}

function loadLinking(options: WebAuthSessionOptions): LinkingLike | undefined {
  if (options.linking !== undefined) return options.linking ?? undefined;
  return loadPeer<{ Linking?: LinkingLike }>('react-native')?.Linking;
}

/** `isAvailable()`: Android answers true; iOS whether SFSafariViewController can run. A throw counts as "no". */
async function inAppBrowserAvailable(browser: InAppBrowserLike): Promise<boolean> {
  try {
    return (await browser.isAvailable()) === true;
  } catch {
    return false;
  }
}

async function closeAuthQuietly(browser: InAppBrowserLike): Promise<void> {
  try {
    // `closeAuth()` is sync in the peer; a build that answers a promise is awaited all the same.
    await Promise.resolve(browser.closeAuth());
  } catch {
    // Dismissal is best effort: the result is already in.
  }
}

/** The in-app browser: `openAuth` → `success.url`, `cancel` / `dismiss` → `null`. */
async function openWithInAppBrowser(browser: InAppBrowserLike, url: string, redirectUrl: string): Promise<string | null> {
  try {
    const result = await browser.openAuth(url, redirectUrl, AUTH_OPTIONS);
    if (result && result.type === 'success' && typeof result.url === 'string' && result.url.length > 0) {
      return result.url;
    }
    return null;
  } catch (error) {
    if (isDismissal(error)) return null;
    throw new GGIDError('social_sign_in_failed', 'The browser could not open the sign-in page.', { cause: error });
  } finally {
    // The promise resolves when the redirect arrives, but iOS sometimes leaves the sheet up.
    await closeAuthQuietly(browser);
  }
}

/** Linking alone: the system browser plus the `url` event, matched by scheme and normalised path. */
function openWithLinking(linking: LinkingLike, url: string, redirectUrl: string): Promise<string | null> {
  return new Promise<string | null>((resolve, reject) => {
    const subscription = linking.addEventListener('url', (event) => {
      if (typeof event.url === 'string' && isCallbackFor(event.url, redirectUrl)) {
        subscription.remove();
        resolve(event.url);
      }
    });
    // Dismissal is not observable with Linking alone: the promise stays
    // pending until a matching URL arrives (documented in the README).
    linking.openURL(url).catch((error: unknown) => {
      subscription.remove();
      reject(new GGIDError('social_sign_in_failed', 'No browser could open the sign-in page.', { cause: error }));
    });
  });
}

/** The SDK's default browser session: the in-app browser (a peer), else React Native's Linking, else `social_sign_in_unavailable`. */
export function createWebAuthSession(options: WebAuthSessionOptions = {}): GGIDWebAuthSession {
  return {
    async open(url: string, redirectUri: string): Promise<string | null> {
      const redirectUrl = redirectTarget(redirectUri || options.redirectUri || '');
      const browser = loadInAppBrowser(options);
      if (browser && (await inAppBrowserAvailable(browser))) {
        return openWithInAppBrowser(browser, url, redirectUrl);
      }
      const linking = loadLinking(options);
      if (linking) return openWithLinking(linking, url, redirectUrl);
      throw unavailable('No browser session peer is installed.');
    },
  };
}

function isDismissal(error: unknown): boolean {
  const code = (error as { code?: string })?.code;
  const message = error instanceof Error ? error.message : typeof error === 'string' ? error : '';
  return code === 'user_cancelled' || code === 'canceled' || code === 'no_authorization' || /cancel/i.test(message);
}
