import { GGIDError } from '../src/errors';
import { createWebAuthSession, InAppBrowserAuthResult, redirectTarget } from '../src/adapters/webAuthSession';
import { LinkingLike } from '../src/adapters';
import { REDIRECT_URI } from './helpers';

const AUTHORIZE = 'https://auth.ggid.dev/oauth/authorize?response_type=code';
const CALLBACK = 'gg.ai.chat:/oauth/callback?code=the-code&state=s1';

/**
 * A fake with ONLY the real peer's shape (`react-native-inappbrowser-reborn` 3.7.1
 * `index.d.ts`: `openAuth` / `isAvailable` / `closeAuth`). Every property the SDK
 * reads is recorded, so a call to an expo-web-browser name would show up here.
 */
function fakeInAppBrowser(script: { available?: boolean | Error; results?: Array<InAppBrowserAuthResult | Error>; onOpenAuth?: () => void }) {
  const accessed: string[] = [];
  const opened: Array<{ url: string; redirectUrl: string; options: Record<string, unknown> | undefined }> = [];
  let closed = 0;
  const peer = {
    async isAvailable(): Promise<boolean> {
      if (script.available instanceof Error) throw script.available;
      return script.available ?? true;
    },
    async openAuth(url: string, redirectUrl: string, options?: Record<string, unknown>): Promise<InAppBrowserAuthResult> {
      opened.push({ url, redirectUrl, options });
      script.onOpenAuth?.();
      const result = script.results?.shift();
      if (result instanceof Error) throw result;
      return result ?? { type: 'cancel' };
    },
    closeAuth(): void {
      closed += 1;
    },
  };
  const proxy = new Proxy(peer, {
    get(target, prop: string) {
      accessed.push(prop);
      return (target as unknown as Record<string, unknown>)[prop];
    },
  });
  return { peer: proxy as unknown as typeof peer, accessed, opened, closes: () => closed };
}

function fakeLinking() {
  let handler: ((event: { url: string }) => void) | null = null;
  let removed = 0;
  const opened: string[] = [];
  const failWith: { error?: Error } = {};
  const linking: LinkingLike = {
    async openURL(url: string): Promise<void> {
      opened.push(url);
      if (failWith.error) throw failWith.error;
    },
    addEventListener(_event: 'url', listener: (event: { url: string }) => void): { remove(): void } {
      handler = listener;
      return {
        remove(): void {
          removed += 1;
          handler = null;
        },
      };
    },
  };
  return {
    linking,
    opened,
    deliver(url: string): void {
      handler?.({ url });
    },
    listenerCount: () => (handler ? 1 : 0),
    removes: () => removed,
    failWith,
  };
}

describe('createWebAuthSession: the in-app browser path (react-native-inappbrowser-reborn)', () => {
  it('calls isAvailable, openAuth(url, redirectUrl, options) and closeAuth - never an expo-web-browser name', async () => {
    const browser = fakeInAppBrowser({ results: [{ type: 'success', url: CALLBACK }] });
    const session = createWebAuthSession({ inAppBrowser: browser.peer, linking: null });

    const callback = await session.open(AUTHORIZE, REDIRECT_URI);

    expect(callback).toBe(CALLBACK);
    expect(browser.accessed).toEqual(expect.arrayContaining(['isAvailable', 'openAuth', 'closeAuth']));
    expect(browser.accessed).not.toContain('openAuthSessionAsync');
    expect(browser.accessed).not.toContain('isAvailableAsync');
    expect(browser.accessed).not.toContain('close');
    expect(browser.accessed).not.toContain('open');
    expect(browser.opened).toHaveLength(1);
  });

  it('passes the FULL registered redirect URI as redirectUrl (Android matches by prefix), and the exact options', async () => {
    const browser = fakeInAppBrowser({ results: [{ type: 'success', url: CALLBACK }] });
    const session = createWebAuthSession({ inAppBrowser: browser.peer, linking: null });

    await session.open(AUTHORIZE, 'gg.ai.chat:/oauth/callback');

    expect(browser.opened[0]).toEqual({
      url: AUTHORIZE,
      redirectUrl: 'gg.ai.chat:/oauth/callback',
      options: { showTitle: false, enableUrlBarHiding: true, enableDefaultShare: false, dismissButtonStyle: 'cancel' },
    });
  });

  it('takes the redirect URI from options when open() is called without one', async () => {
    const browser = fakeInAppBrowser({ results: [{ type: 'cancel' }] });
    const session = createWebAuthSession({ redirectUri: 'dev.liop.gg.ggaidoodle:/oauth/callback', inAppBrowser: browser.peer, linking: null });
    await session.open(AUTHORIZE, '');
    expect(browser.opened[0].redirectUrl).toBe('dev.liop.gg.ggaidoodle:/oauth/callback');
  });

  it('widens a bare scheme (what 0.1.0 passed) to "scheme:/" so iOS still reads a scheme and Android a path boundary', () => {
    expect(redirectTarget('gg.ai.chat')).toBe('gg.ai.chat:/');
    expect(redirectTarget(' gg.ai.chat:/oauth/callback ')).toBe('gg.ai.chat:/oauth/callback');
    expect(redirectTarget('dev.liop.gg.ggaidoodle:/oauth/callback')).toBe('dev.liop.gg.ggaidoodle:/oauth/callback');
  });

  it('maps cancel and dismiss to null, and a success without a URL to null too', async () => {
    for (const result of [{ type: 'cancel' }, { type: 'dismiss' }, { type: 'success', url: '' }] as InAppBrowserAuthResult[]) {
      const browser = fakeInAppBrowser({ results: [result] });
      const session = createWebAuthSession({ inAppBrowser: browser.peer, linking: null });
      await expect(session.open(AUTHORIZE, REDIRECT_URI)).resolves.toBeNull();
      expect(browser.closes()).toBe(1);
    }
  });

  it('calls closeAuth() in finally - after success, after cancel, and after openAuth threw', async () => {
    const ok = fakeInAppBrowser({ results: [{ type: 'success', url: CALLBACK }] });
    await createWebAuthSession({ inAppBrowser: ok.peer, linking: null }).open(AUTHORIZE, REDIRECT_URI);
    expect(ok.closes()).toBe(1);

    const cancelled = fakeInAppBrowser({ results: [{ type: 'cancel' }] });
    await createWebAuthSession({ inAppBrowser: cancelled.peer, linking: null }).open(AUTHORIZE, REDIRECT_URI);
    expect(cancelled.closes()).toBe(1);

    const broken = fakeInAppBrowser({ results: [new Error('no browser activity')] });
    await expect(createWebAuthSession({ inAppBrowser: broken.peer, linking: null }).open(AUTHORIZE, REDIRECT_URI)).rejects.toMatchObject({ code: 'social_sign_in_failed' });
    expect(broken.closes()).toBe(1);
  });

  it('a rejection that is a dismissal resolves null; closeAuth() failing does not spoil the result', async () => {
    const dismissed = fakeInAppBrowser({ results: [Object.assign(new Error('The user canceled'), { code: 'user_cancelled' })] });
    await expect(createWebAuthSession({ inAppBrowser: dismissed.peer, linking: null }).open(AUTHORIZE, REDIRECT_URI)).resolves.toBeNull();

    const success = fakeInAppBrowser({ results: [{ type: 'success', url: CALLBACK }] });
    const peer = success.peer as unknown as { closeAuth(): void };
    peer.closeAuth = (): void => {
      throw new Error('already closed');
    };
    await expect(createWebAuthSession({ inAppBrowser: success.peer, linking: null }).open(AUTHORIZE, REDIRECT_URI)).resolves.toBe(CALLBACK);
  });

  it('hands the callback back in whatever spelling iOS produced - the client normalises it', async () => {
    for (const spelling of ['gg.ai.chat:/oauth/callback?code=c&state=s', 'gg.ai.chat://oauth/callback?code=c&state=s', 'gg.ai.chat:///oauth/callback?code=c&state=s']) {
      const browser = fakeInAppBrowser({ results: [{ type: 'success', url: spelling }] });
      await expect(createWebAuthSession({ inAppBrowser: browser.peer, linking: null }).open(AUTHORIZE, REDIRECT_URI)).resolves.toBe(spelling);
    }
  });
});

describe('createWebAuthSession: fallbacks', () => {
  it('isAvailable() false, or throwing, means no in-app browser here: Linking takes over', async () => {
    for (const available of [false, new Error('RNInAppBrowser is undefined')]) {
      const browser = fakeInAppBrowser({ available });
      const linking = fakeLinking();
      const session = createWebAuthSession({ inAppBrowser: browser.peer, linking: linking.linking });
      const pending = session.open(AUTHORIZE, REDIRECT_URI);
      // Let the awaited isAvailable() settle before the Linking fallback is expected.
      for (let tick = 0; tick < 5; tick += 1) await Promise.resolve();
      expect(browser.opened).toHaveLength(0);
      expect(linking.opened).toEqual([AUTHORIZE]);
      linking.deliver(CALLBACK);
      await expect(pending).resolves.toBe(CALLBACK);
    }
  });

  it('without any peer the sign-in is social_sign_in_unavailable', async () => {
    await expect(createWebAuthSession({ inAppBrowser: null, linking: null }).open(AUTHORIZE, REDIRECT_URI)).rejects.toMatchObject({ code: 'social_sign_in_unavailable' });
  });

  it('Linking alone: openURL, then the first url event that is a callback for the redirect URI - in any slash spelling', async () => {
    const linking = fakeLinking();
    const session = createWebAuthSession({ inAppBrowser: null, linking: linking.linking });
    const pending = session.open(AUTHORIZE, REDIRECT_URI);
    expect(linking.opened).toEqual([AUTHORIZE]);
    expect(linking.listenerCount()).toBe(1);

    // Other URLs are ignored: another scheme, the right scheme with another path, a path that merely starts like ours.
    linking.deliver('https://auth.ggid.dev/oauth/authorize?x=1');
    linking.deliver('dev.liop.gg.ggaidoodle:/oauth/callback?code=other');
    linking.deliver('gg.ai.chat:/other?code=x');
    linking.deliver('gg.ai.chat:/oauth/callbackx?code=x');
    expect(linking.listenerCount()).toBe(1);

    const delivered = 'gg.ai.chat://oauth/callback?code=c&state=s';
    linking.deliver(delivered);
    await expect(pending).resolves.toBe(delivered);
    expect(linking.listenerCount()).toBe(0);
    expect(linking.removes()).toBe(1);

    // The other two spellings resolve as well, each on a fresh session.
    for (const spelling of ['gg.ai.chat:/oauth/callback?code=c', 'gg.ai.chat:///oauth/callback?code=c']) {
      const other = fakeLinking();
      const next = createWebAuthSession({ inAppBrowser: null, linking: other.linking }).open(AUTHORIZE, REDIRECT_URI);
      other.deliver(spelling);
      await expect(next).resolves.toBe(spelling);
    }
  });

  it('Linking alone: when no browser can open the URL the sign-in fails and the listener is removed', async () => {
    const linking = fakeLinking();
    linking.failWith.error = new Error('no activity found');
    const session = createWebAuthSession({ inAppBrowser: null, linking: linking.linking });
    await expect(session.open(AUTHORIZE, REDIRECT_URI)).rejects.toMatchObject({ code: 'social_sign_in_failed' });
    expect(linking.listenerCount()).toBe(0);
  });
});

describe('GGIDError surface used by the adapter', () => {
  it('is a GGIDError with a cause for a failed open', async () => {
    const browser = fakeInAppBrowser({ results: [new Error('boom')] });
    const error = (await createWebAuthSession({ inAppBrowser: browser.peer, linking: null }).open(AUTHORIZE, REDIRECT_URI).then(
      () => null,
      (e: unknown) => e,
    )) as GGIDError | null;
    expect(error).toBeInstanceOf(GGIDError);
    expect(error?.code).toBe('social_sign_in_failed');
    expect((error?.cause as Error).message).toBe('boom');
  });
});
