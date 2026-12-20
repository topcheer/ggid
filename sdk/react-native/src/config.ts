/**
 * Config resolution and validation, ported from `GGIDConfig.swift` (`validate()`,
 * `Endpoints.standard(for:)`, `socialRedirectScheme`).
 */

import { GGIDConfig, DEFAULT_ENDPOINTS, DEFAULT_ISSUER, DEFAULT_SCOPES, DEFAULT_TENANT_ID, ResolvedGGIDConfig } from './types';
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
    endpoints: { ...DEFAULT_ENDPOINTS, ...(input.endpoints ?? {}) },
  };
}

export function scopeString(scopes: readonly string[]): string {
  return scopes.join(' ');
}
