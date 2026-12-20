/**
 * The browser session of the sign-in flows (`GGIDWebAuthenticationSession`):
 * opens the authorize URL and resolves with the first URL that uses the
 * app's redirect scheme - or `null` when the person dismissed the browser.
 *
 * Two optional peers, both required lazily on first use:
 *
 * 1. `react-native-inappbrowser-reborn` - `openAuthSessionAsync` returns the
 *    real callback URL (`?code=...&state=...`); the SDK exchanges the code
 *    with its own PKCE verifier. Default when installed: it opens any URL,
 *    including the connector and consent URLs that are not OAuth authorize
 *    endpoints.
 * 2. `react-native-app-auth` - `authorize()` runs the whole authorization-code
 *    flow (ASWebAuthenticationSession / Custom Tabs) *and* exchanges the code
 *    itself, so it never hands the callback URL to JS. The adapter returns a
 *    synthetic callback carrying the tokens it received:
 *    `<redirectUri>#access_token=...&id_token=...&refresh_token=...&expires_in=...&state=...`,
 *    which `GGIDClient.completeSignIn` turns into a session without a second
 *    exchange (the shape `completeSocialSignIn` accepts from legacy services).
 *    AppAuth verifies the OAuth `state` internally.
 * 3. `react-native` `Linking` alone - `openURL` plus the `url` event; cannot
 *    observe dismissal (documented in the README).
 */

import { GGIDError } from '../errors';
import { encodeForm, parseQuery } from '../form';
import { lazyRequire } from '../lazy';
import { GGIDWebAuthSession } from '../types';

export interface AppAuthResult {
  accessToken?: string;
  idToken?: string;
  refreshToken?: string;
  accessTokenExpirationDate?: string | number;
  scopes?: string[];
  authorizationCode?: string;
}

export type AppAuthLike = (config: Record<string, unknown>) => Promise<AppAuthResult>;

export interface InAppBrowserLike {
  isAvailableAsync?(): Promise<boolean>;
  openAuthSessionAsync(url: string, redirectScheme: string, options?: Record<string, unknown>): Promise<string | null>;
  close?(): Promise<void>;
}

export interface LinkingLike {
  openURL(url: string): Promise<void>;
  addEventListener(event: 'url', handler: (event: { url: string }) => void): { remove(): void };
}

export interface WebAuthSessionOptions {
  /** `in-app-browser` (default) or `app-auth`. */
  prefer?: 'in-app-browser' | 'app-auth';
  /** Injected for tests. */
  appAuth?: AppAuthLike;
  inAppBrowser?: InAppBrowserLike;
  linking?: LinkingLike;
}

function unavailable(detail: string): GGIDError {
  return new GGIDError(
    'social_sign_in_unavailable',
    `${detail} Install react-native-inappbrowser-reborn or react-native-app-auth, or pass deps.webAuth.`,
  );
}

function loadAppAuth(options: WebAuthSessionOptions): AppAuthLike | undefined {
  if (options.appAuth) return options.appAuth;
  const mod: unknown = lazyRequire('react-native-app-auth');
  if (!mod) return undefined;
  if (typeof mod === 'function') return mod as AppAuthLike;
  const authorize = (mod as { authorize?: unknown }).authorize;
  return typeof authorize === 'function' ? (authorize as AppAuthLike).bind(mod) : undefined;
}

function loadInAppBrowser(options: WebAuthSessionOptions): InAppBrowserLike | undefined {
  if (options.inAppBrowser) return options.inAppBrowser;
  const mod: unknown = lazyRequire('react-native-inappbrowser-reborn');
  if (!mod || typeof mod !== 'object') return undefined;
  const def = (mod as { default?: unknown }).default;
  return def && typeof def === 'object' ? (def as InAppBrowserLike) : (mod as InAppBrowserLike);
}

function loadLinking(options: WebAuthSessionOptions): LinkingLike | undefined {
  if (options.linking) return options.linking;
  const mod: unknown = lazyRequire('react-native');
  if (!mod || typeof mod !== 'object') return undefined;
  return (mod as { Linking?: LinkingLike }).Linking;
}

/** The SDK's default browser session: in-app browser when installed, else app-auth, else Linking. */
export function createWebAuthSession(options: WebAuthSessionOptions = {}): GGIDWebAuthSession {
  const prefer = options.prefer ?? 'in-app-browser';

  async function openWithInAppBrowser(browser: InAppBrowserLike, url: string, redirectScheme: string): Promise<string | null> {
    if (typeof browser.isAvailableAsync === 'function' && !(await browser.isAvailableAsync())) {
      throw unavailable('No in-app browser is available on this device.');
    }
    try {
      const redirectUrl = await browser.openAuthSessionAsync(url, redirectScheme, {
        showTitle: false,
        enableUrlBarHiding: true,
        enableDefaultShare: false,
      });
      return redirectUrl ?? null;
    } catch (error) {
      if (isDismissal(error)) return null;
      throw new GGIDError('social_sign_in_failed', 'The browser could not open the sign-in page.', { cause: error });
    } finally {
      await browser.close?.().catch(() => undefined);
    }
  }

  /** app-auth: derive its config from the authorize URL and hand back a synthetic callback with the tokens. */
  async function openWithAppAuth(authorize: AppAuthLike, url: string): Promise<string | null> {
    const query = parseQuery(url);
    const origin = /^(https?:\/\/[^/]+)/.exec(url)?.[1];
    const path = /^https?:\/\/[^/]+(\/[^?#]*)/.exec(url)?.[1] ?? '';
    const clientId = query.client_id;
    const redirectUrl = query.redirect_uri;
    if (!origin || !clientId || !redirectUrl) {
      throw new GGIDError('invalid_configuration', 'The sign-in URL is not an authorize URL app-auth can derive a configuration from.');
    }
    const additionalParameters: Record<string, string> = {};
    if (query.nonce) additionalParameters.nonce = query.nonce;
    if (query.state) additionalParameters.state = query.state;
    const config: Record<string, unknown> = {
      issuer: origin,
      clientId,
      redirectUrl,
      scopes: (query.scope ?? '').split(' ').filter(Boolean),
      usePKCE: true,
      additionalParameters,
    };
    // The connector start URL is not `/<something>/authorize`: name it explicitly.
    if (!/\/authorize$/.test(path)) config.authorizationEndpoint = `${origin}${path}`;
    let result: AppAuthResult;
    try {
      result = await authorize(config);
    } catch (error) {
      if (isDismissal(error)) return null;
      throw new GGIDError('social_sign_in_failed', 'The sign-in could not be completed.', { cause: error });
    }
    if (!result?.accessToken) return null;
    const params: Record<string, string | undefined> = {
      access_token: result.accessToken,
      id_token: result.idToken ?? undefined,
      refresh_token: result.refreshToken ?? undefined,
      token_type: 'Bearer',
      expires_in: String(expirationSeconds(result.accessTokenExpirationDate)),
      scope: result.scopes && result.scopes.length > 0 ? result.scopes.join(' ') : undefined,
      state: query.state,
    };
    return `${redirectUrl}#${encodeForm(params)}`;
  }

  async function openWithLinking(linking: LinkingLike, url: string, redirectScheme: string): Promise<string | null> {
    const prefix = `${redirectScheme.toLowerCase()}:`;
    return new Promise<string | null>((resolve, reject) => {
      const subscription = linking.addEventListener('url', (event) => {
        if (event.url.toLowerCase().startsWith(prefix)) {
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

  return {
    async open(url: string, redirectScheme: string): Promise<string | null> {
      const appAuth = loadAppAuth(options);
      const browser = loadInAppBrowser(options);
      if (prefer === 'app-auth') {
        if (appAuth) return openWithAppAuth(appAuth, url);
      }
      if (browser) return openWithInAppBrowser(browser, url, redirectScheme);
      if (appAuth) return openWithAppAuth(appAuth, url);
      const linking = loadLinking(options);
      if (linking) return openWithLinking(linking, url, redirectScheme);
      throw unavailable('No browser session peer is installed.');
    },
  };
}

function isDismissal(error: unknown): boolean {
  const code = (error as { code?: string })?.code;
  const message = error instanceof Error ? error.message : typeof error === 'string' ? error : '';
  return code === 'user_cancelled' || code === 'canceled' || code === 'no_authorization' || /cancel/i.test(message);
}

function expirationSeconds(value: string | number | undefined): number {
  if (value === undefined) return 3600;
  const date = typeof value === 'number' ? new Date(value) : new Date(value);
  const seconds = Math.floor((date.getTime() - Date.now()) / 1000);
  return Number.isFinite(seconds) && seconds > 0 ? seconds : 3600;
}
