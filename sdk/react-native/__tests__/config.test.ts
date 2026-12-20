import { deriveRedirectScheme, isCallbackFor, normaliseCallback, resolveConfig, schemeOf, validateConfig } from '../src/config';
import { GGIDError } from '../src/errors';
import { DEFAULT_ENDPOINTS, DEFAULT_FETCH_TIMEOUT_MS, DEFAULT_ISSUER, DEFAULT_REFRESH_TIMEOUT_MS, DEFAULT_SCOPES, DEFAULT_TENANT_ID } from '../src/types';

describe('redirect scheme', () => {
  it('is derived from the redirect URI', () => {
    expect(deriveRedirectScheme('gg.ai.chat:/oauth/callback')).toBe('gg.ai.chat');
    expect(deriveRedirectScheme('https://app.example/cb')).toBe('https');
    expect(deriveRedirectScheme('MyApp://callback?x=1')).toBe('MyApp');
    expect(schemeOf('not a url')).toBeUndefined();
  });
});

describe('callback spelling (normaliseCallback / isCallbackFor)', () => {
  it('scheme:/path, scheme://path and scheme:///path are one callback; the query and fragment stay', () => {
    for (const spelling of ['gg.ai.chat:/oauth/callback', 'gg.ai.chat://oauth/callback', 'gg.ai.chat:///oauth/callback']) {
      expect(normaliseCallback(`${spelling}?code=a&state=s`)).toBe('gg.ai.chat:/oauth/callback?code=a&state=s');
      expect(normaliseCallback(`${spelling}#access_token=t&state=s`)).toBe('gg.ai.chat:/oauth/callback#access_token=t&state=s');
    }
    expect(normaliseCallback('GG.AI.CHAT:/oauth/callback?code=a')).toBe('gg.ai.chat:/oauth/callback?code=a');
    expect(normaliseCallback('  oauth/callback?code=a  ')).toBe('oauth/callback?code=a');
  });

  it('matches the registered redirect URI in every spelling, by scheme and path, and refuses other paths / schemes', () => {
    const registered = 'gg.ai.chat:/oauth/callback';
    for (const spelling of ['gg.ai.chat:/oauth/callback', 'gg.ai.chat://oauth/callback', 'gg.ai.chat:///oauth/callback']) {
      expect(isCallbackFor(`${spelling}?code=a&state=s`, registered)).toBe(true);
      expect(isCallbackFor(`${spelling}#access_token=t`, registered)).toBe(true);
      expect(isCallbackFor(spelling, registered)).toBe(true);
    }
    expect(isCallbackFor('GG.AI.CHAT://oauth/callback?code=a', registered)).toBe(true);
    expect(isCallbackFor('gg.ai.chat:/oauth/callbackx?code=a', registered)).toBe(false);
    expect(isCallbackFor('gg.ai.chat:/other?code=a', registered)).toBe(false);
    expect(isCallbackFor('dev.liop.gg.ggaidoodle:/oauth/callback?code=a', registered)).toBe(false);
    expect(isCallbackFor('https://evil.example/oauth/callback?code=a', registered)).toBe(false);
    // A bare scheme (what 0.1.0 passed around) matches by scheme only.
    expect(isCallbackFor('gg.ai.chat://oauth/callback?code=a', 'gg.ai.chat')).toBe(true);
    expect(isCallbackFor('other:/oauth/callback?code=a', 'gg.ai.chat')).toBe(false);
  });
});

describe('resolveConfig', () => {
  it('applies the Swift defaults', () => {
    const config = resolveConfig({ clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback' });
    expect(config).toEqual({
      issuer: DEFAULT_ISSUER,
      clientId: 'client-123',
      tenantId: DEFAULT_TENANT_ID,
      redirectUri: 'gg.ai.chat:/oauth/callback',
      redirectScheme: 'gg.ai.chat',
      scopes: [...DEFAULT_SCOPES],
      locale: 'en',
      automaticallyApproveConsent: true,
      authorizeRedirect: 'browser',
      accountChoice: 'prompt',
      fetchTimeoutMs: DEFAULT_FETCH_TIMEOUT_MS,
      refreshTimeoutMs: DEFAULT_REFRESH_TIMEOUT_MS,
      endpoints: DEFAULT_ENDPOINTS,
    });
  });

  it('honours overrides, trims, strips trailing slashes and merges endpoints', () => {
    const config = resolveConfig({
      issuer: 'https://staging.ggid.dev/',
      clientId: '  client-123  ',
      tenantId: 'tenant-9',
      redirectUri: 'com.example.app:/cb',
      redirectScheme: 'com.example.app',
      scopes: ['openid', 'offline_access'],
      locale: 'zh-CN',
      automaticallyApproveConsent: false,
      accountChoice: 'create',
      fetchTimeoutMs: 0,
      refreshTimeoutMs: 45000,
      endpoints: { token: '/custom/token' },
    });
    expect(config.issuer).toBe('https://staging.ggid.dev');
    expect(config.clientId).toBe('client-123');
    expect(config.tenantId).toBe('tenant-9');
    expect(config.redirectScheme).toBe('com.example.app');
    expect(config.scopes).toEqual(['openid', 'offline_access']);
    expect(config.locale).toBe('zh-CN');
    expect(config.automaticallyApproveConsent).toBe(false);
    expect(config.accountChoice).toBe('create');
    expect(config.fetchTimeoutMs).toBe(0);
    expect(config.refreshTimeoutMs).toBe(45000);
    expect(config.endpoints.token).toBe('/custom/token');
    expect(config.endpoints.authorize).toBe('/oauth/authorize');
  });
});

describe('validateConfig (GGIDConfig.validate)', () => {
  const base = { clientId: 'client-123', redirectUri: 'gg.ai.chat:/oauth/callback' };

  it('accepts the production shape', () => {
    expect(validateConfig(base)).toEqual([]);
  });

  it('requires a client id and a tenant id', () => {
    expect(validateConfig({ ...base, clientId: '' })).toContain('clientID is empty');
    expect(validateConfig({ ...base, clientId: '   ' })).toContain('clientID is empty');
    expect(validateConfig({ ...base, tenantId: '' })).toContain('tenantID is empty');
  });

  it('requires non-empty space-free scope tokens', () => {
    expect(validateConfig({ ...base, scopes: [] })).toContain('scopes must be non-empty space-free tokens');
    expect(validateConfig({ ...base, scopes: ['openid', ''] })).toContain('scopes must be non-empty space-free tokens');
    expect(validateConfig({ ...base, scopes: ['openid profile'] })).toContain('scopes must be non-empty space-free tokens');
    expect(validateConfig({ ...base, scopes: ['openid', 'custom:read'] })).toEqual([]);
  });

  it('requires https except for localhost, and no query or fragment', () => {
    expect(validateConfig({ ...base, issuer: 'http://auth.example.com' })).toContain('issuer must use https (http is allowed for localhost only)');
    expect(validateConfig({ ...base, issuer: 'http://localhost:8080' })).toEqual([]);
    expect(validateConfig({ ...base, issuer: 'http://127.0.0.1:8080' })).toEqual([]);
    expect(validateConfig({ ...base, issuer: 'https://auth.ggid.dev?x=1' })).toContain('issuer must not contain a query or fragment');
    expect(validateConfig({ ...base, issuer: 'https://auth.ggid.dev#frag' })).toContain('issuer must not contain a query or fragment');
    expect(validateConfig({ ...base, issuer: 'auth.ggid.dev' })[0]).toContain('issuer must be an absolute URL');
  });

  it('requires a redirect URI with a scheme, no whitespace and no fragment', () => {
    expect(validateConfig({ ...base, redirectUri: '' })).toContain('the authorizationCode flow needs a redirect URI without whitespace');
    expect(validateConfig({ ...base, redirectUri: 'gg.ai.chat:/call back' })).toContain('the authorizationCode flow needs a redirect URI without whitespace');
    expect(validateConfig({ ...base, redirectUri: 'oauth/callback' })).toContain('redirectUri must be a URL with a scheme and no whitespace');
    expect(validateConfig({ ...base, redirectUri: 'gg.ai.chat:/cb#frag' })).toContain('redirectUri must not contain a fragment (the callback code arrives in the query)');
  });

  it('requires accountChoice to be prompt or create, and both timeouts to be non-negative numbers of milliseconds', () => {
    expect(validateConfig({ ...base, accountChoice: 'prompt' })).toEqual([]);
    expect(validateConfig({ ...base, accountChoice: 'create' })).toEqual([]);
    expect(validateConfig({ ...base, accountChoice: 'silent' as never })).toContain("accountChoice must be one of prompt, create");
    expect(validateConfig({ ...base, fetchTimeoutMs: 5000 })).toEqual([]);
    expect(validateConfig({ ...base, fetchTimeoutMs: 0 })).toEqual([]);
    expect(validateConfig({ ...base, fetchTimeoutMs: -1 })).toContain('fetchTimeoutMs must be a non-negative number of milliseconds');
    expect(validateConfig({ ...base, fetchTimeoutMs: Number.POSITIVE_INFINITY })).toContain('fetchTimeoutMs must be a non-negative number of milliseconds');
    expect(validateConfig({ ...base, fetchTimeoutMs: '20000' as never })).toContain('fetchTimeoutMs must be a non-negative number of milliseconds');
    expect(validateConfig({ ...base, refreshTimeoutMs: 30000 })).toEqual([]);
    expect(validateConfig({ ...base, refreshTimeoutMs: 0 })).toEqual([]);
    expect(validateConfig({ ...base, refreshTimeoutMs: -1 })).toContain('refreshTimeoutMs must be a non-negative number of milliseconds');
    expect(validateConfig({ ...base, refreshTimeoutMs: Number.NaN })).toContain('refreshTimeoutMs must be a non-negative number of milliseconds');
    expect(validateConfig({ ...base, refreshTimeoutMs: '0' as never })).toContain('refreshTimeoutMs must be a non-negative number of milliseconds');
  });

  it('resolveConfig throws one invalid_configuration listing every problem', () => {
    let thrown: unknown;
    try {
      resolveConfig({ clientId: '', redirectUri: 'no-scheme', issuer: 'http://evil.example' });
    } catch (error) {
      thrown = error;
    }
    expect(thrown).toBeInstanceOf(GGIDError);
    const error = thrown as GGIDError;
    expect(error.code).toBe('invalid_configuration');
    expect(error.message).toContain('clientID is empty');
    expect(error.message).toContain('issuer must use https');
    expect(error.message).toContain('redirectUri must be a URL with a scheme');
  });
});
