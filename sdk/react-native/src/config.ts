/**
 * Config resolution and validation, ported from `GGIDConfig.swift` (`validate()`,
 * `Endpoints.standard(for:)`, `socialRedirectScheme`).
 */

import { GGIDAccountChoiceMode, GGIDAuthorizeRedirect, GGIDConfig, DEFAULT_ENDPOINTS, DEFAULT_FETCH_TIMEOUT_MS, DEFAULT_ISSUER, DEFAULT_REFRESH_TIMEOUT_MS, DEFAULT_SCOPES, DEFAULT_TENANT_ID, ResolvedGGIDConfig } from './types';
import { GGIDError } from './errors';

/** `String.nonEmpty`: trimmed when non-blank, else `undefined`. */
export function nonEmpty(value: string | undefined | null): string | undefined {
  if (typeof value !== 'string') return undefined;
  const trimmed = value.trim();
  return trimmed.length > 0 ? trimmed : undefined;
}

export interface ParsedUrl {
  scheme: string;
  host: string;
  path: string;
  query: string | undefined;
  fragment: string | undefined;
}

/** Minimal URL split (scheme://host/path?query#fragment) - `URL` is not relied upon in Hermes. */
export function parseUrl(url: string): ParsedUrl | null {
  const match = /^([A-Za-z][A-Za-z0-9+.\-]*):\/\/([^/?#]*)([^?#]*)(?:\?([^#]*))?(?:#(.*))?$/.exec(url);
  if (!match) return null;
  const host = match[2].length > 0 ? match[2].split('@').pop() as string : '';
  return { scheme: match[1], host: host.split(':')[0], path: match[3], query: match[4], fragment: match[5] };
}

/** Scheme of a URI: what the browser has to come back to. `undefined` when there is none. */
export function schemeOf(uri: string): string | undefined {
  const match = /^([A-Za-z][A-Za-z0-9+.\-]*):/.exec(uri);
  return match ? match[1] : undefined;
}

export function deriveRedirectScheme(redirectUri: string): string {
  return schemeOf(redirectUri) ?? '';
}

const ACCOUNT_CHOICE_MODES: readonly GGIDAccountChoiceMode[] = ['prompt', 'create'];
const AUTHORIZE_REDIRECT_MODES: readonly GGIDAuthorizeRedirect[] = ['browser', 'api'];

const CALLBACK = /^([A-Za-z][A-Za-z0-9+.\-]*):(\/*)([^?#]*)([?#].*)?$/;

/**
 * One spelling for a callback URL: the slashes after the scheme collapsed to
 * one, so `gg.ai.chat:/oauth/callback`, `gg.ai.chat://oauth/callback` and
 * `gg.ai.chat:///oauth/callback` - which iOS hands back interchangeably for
 * the registered `gg.ai.chat:/oauth/callback` - compare equal. The scheme is
 * lowercased; path, query and fragment stay as they are. A string without a
 * scheme is returned trimmed.
 */
export function normaliseCallback(url: string): string {
  const trimmed = url.trim();
  const match = CALLBACK.exec(trimmed);
  if (!match) return trimmed;
  return `${match[1].toLowerCase()}:/${match[3]}${match[4] ?? ''}`;
}

/**
 * Whether `url` is a callback for the registered `redirectUri`: the same
 * scheme and the same path, whatever the slash spelling (`normaliseCallback`),
 * followed by nothing, a query or a fragment. A bare scheme matches by scheme only.
 */
export function isCallbackFor(url: string, redirectUri: string): boolean {
  const target = normaliseCallback(redirectUri).split(/[?#]/)[0];
  if (!target.includes(':')) return schemeOf(url)?.toLowerCase() === target.toLowerCase();
  const candidate = normaliseCallback(url);
  if (!candidate.startsWith(target)) return false;
  const rest = candidate.slice(target.length);
  return rest.length === 0 || rest[0] === '?' || rest[0] === '#';
}

/** `validate()` of `GGIDConfig.swift`, plus the redirect-scheme checks the RN flows rely on. */
export function validateConfig(input: GGIDConfig): string[] {
  const problems: string[] = [];
  if (!nonEmpty(input.clientId)) problems.push('clientID is empty');
  if (!nonEmpty(input.tenantId ?? DEFAULT_TENANT_ID)) problems.push('tenantID is empty');
  const scopes = input.scopes ?? [...DEFAULT_SCOPES];
  if (scopes.length === 0 || scopes.some((s) => !nonEmpty(s) || /\s/.test(s))) {
    problems.push('scopes must be non-empty space-free tokens');
  }
  const issuer = nonEmpty(input.issuer) ?? DEFAULT_ISSUER;
  const parsed = parseUrl(issuer);
  if (!parsed) {
    problems.push('issuer must be an absolute URL (https://host) without a query or fragment');
  } else {
    const scheme = parsed.scheme.toLowerCase();
    if (scheme !== 'https') {
      const local = ['localhost', '127.0.0.1', '::1', '[::1]'].includes(parsed.host);
      if (scheme !== 'http' || !local) {
        problems.push('issuer must use https (http is allowed for localhost only)');
      }
    }
    if (parsed.query !== undefined || parsed.fragment !== undefined) {
      problems.push('issuer must not contain a query or fragment');
    }
  }
  const redirect = nonEmpty(input.redirectUri);
  if (!redirect || /\s/.test(input.redirectUri)) {
    problems.push('the authorizationCode flow needs a redirect URI without whitespace');
  } else {
    const redirectScheme = nonEmpty(input.redirectScheme) ?? schemeOf(redirect);
    if (!redirectScheme) {
      problems.push('redirectUri must be a URL with a scheme and no whitespace');
    } else if (redirect.includes('#')) {
      problems.push('redirectUri must not contain a fragment (the callback code arrives in the query)');
    }
  }
  if (input.accountChoice !== undefined && !ACCOUNT_CHOICE_MODES.includes(input.accountChoice)) {
    problems.push(`accountChoice must be one of ${ACCOUNT_CHOICE_MODES.join(', ')}`);
  }
  if (input.authorizeRedirect !== undefined && !AUTHORIZE_REDIRECT_MODES.includes(input.authorizeRedirect)) {
    problems.push(`authorizeRedirect must be one of ${AUTHORIZE_REDIRECT_MODES.join(', ')}`);
  }
  const timeout = input.fetchTimeoutMs;
  if (timeout !== undefined && (typeof timeout !== 'number' || !Number.isFinite(timeout) || timeout < 0)) {
    problems.push('fetchTimeoutMs must be a non-negative number of milliseconds');
  }
  const refreshTimeout = input.refreshTimeoutMs;
  if (refreshTimeout !== undefined && (typeof refreshTimeout !== 'number' || !Number.isFinite(refreshTimeout) || refreshTimeout < 0)) {
    problems.push('refreshTimeoutMs must be a non-negative number of milliseconds');
  }
  return problems;
}

/** Every default applied. Throws `invalid_configuration` listing every problem (`GGIDClient.init`). */
export function resolveConfig(input: GGIDConfig): ResolvedGGIDConfig {
  const problems = validateConfig(input);
  if (problems.length > 0) {
    throw new GGIDError('invalid_configuration', problems.join('; '));
  }
  const issuer = (nonEmpty(input.issuer) ?? DEFAULT_ISSUER).replace(/\/+$/, '');
  const redirectUri = (nonEmpty(input.redirectUri) as string).trim();
  return {
    issuer,
    clientId: (nonEmpty(input.clientId) as string).trim(),
    tenantId: nonEmpty(input.tenantId) ?? DEFAULT_TENANT_ID,
    redirectUri,
    redirectScheme: nonEmpty(input.redirectScheme) ?? deriveRedirectScheme(redirectUri),
    scopes: (input.scopes ?? [...DEFAULT_SCOPES]).map((s) => s.trim()),
    locale: nonEmpty(input.locale) ?? 'en',
    automaticallyApproveConsent: input.automaticallyApproveConsent ?? true,
    authorizeRedirect: input.authorizeRedirect ?? 'browser',
    accountChoice: input.accountChoice ?? 'prompt',
    fetchTimeoutMs: input.fetchTimeoutMs ?? DEFAULT_FETCH_TIMEOUT_MS,
    refreshTimeoutMs: input.refreshTimeoutMs ?? DEFAULT_REFRESH_TIMEOUT_MS,
    endpoints: { ...DEFAULT_ENDPOINTS, ...(input.endpoints ?? {}) },
  };
}

export function scopeString(scopes: readonly string[]): string {
  return scopes.join(' ');
}
