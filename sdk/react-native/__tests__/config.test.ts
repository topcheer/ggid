import { deriveRedirectScheme, resolveConfig, schemeOf, validateConfig } from '../src/config';
import { GGIDError } from '../src/errors';
import { DEFAULT_ENDPOINTS, DEFAULT_ISSUER, DEFAULT_SCOPES, DEFAULT_TENANT_ID } from '../src/types';

describe('redirect scheme', () => {
  it('is derived from the redirect URI', () => {
    expect(deriveRedirectScheme('gg.ai.chat:/oauth/callback')).toBe('gg.ai.chat');
    expect(deriveRedirectScheme('https://app.example/cb')).toBe('https');
    expect(deriveRedirectScheme('MyApp://callback?x=1')).toBe('MyApp');
    expect(schemeOf('not a url')).toBeUndefined();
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
      endpoints: { token: '/custom/token' },
    });
    expect(config.issuer).toBe('https://staging.ggid.dev');
    expect(config.clientId).toBe('client-123');
    expect(config.tenantId).toBe('tenant-9');
    expect(config.redirectScheme).toBe('com.example.app');
    expect(config.scopes).toEqual(['openid', 'offline_access']);
    expect(config.locale).toBe('zh-CN');
    expect(config.automaticallyApproveConsent).toBe(false);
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
