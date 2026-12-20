/**
 * ID token payload access (`IDTokenClaims.decode`): base64url decode, no
 * verification. The token arrived over TLS straight from the token endpoint;
 * the client checks `nonce` against the sign-in attempt. Values are for
 * display only, never for authorization decisions.
 */

import { base64urlToString } from './base64url';

export interface JwtParts {
  header: Record<string, unknown>;
  payload: Record<string, unknown>;
  signature: string;
}

export interface IDTokenClaims {
  sub: string;
  iss?: string;
  aud: string[];
  name?: string;
  email?: string;
  emailVerified?: boolean;
  tenantId?: string;
  nonce?: string;
  issuedAt?: number;
  /** Epoch seconds. */
  expiresAt?: number;
}

function parseObject(json: string): Record<string, unknown> | null {
  try {
    const value: unknown = JSON.parse(json);
    return typeof value === 'object' && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

/** Split a JWT into header / payload / signature. `null` when it is not a JWT or the payload is not JSON. */
export function decodeJwt(token: string): JwtParts | null {
  const parts = token.split('.');
  if (parts.length < 2 || parts[0].length === 0 || parts[1].length === 0) return null;
  let header: Record<string, unknown> | null;
  let payload: Record<string, unknown> | null;
  try {
    header = parseObject(base64urlToString(parts[0]));
    payload = parseObject(base64urlToString(parts[1]));
  } catch {
    return null;
  }
  if (!header || !payload) return null;
  return { header, payload, signature: parts[2] ?? '' };
}

function asString(value: unknown): string | undefined {
  return typeof value === 'string' && value.length > 0 ? value : undefined;
}

function asNumber(value: unknown): number | undefined {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.length > 0) {
    const n = Number(value);
    if (Number.isFinite(n)) return n;
  }
  return undefined;
}

/** `IDTokenClaims.decode`: `sub` is required, everything else is read when present. */
export function decodeIdTokenClaims(idToken: string): IDTokenClaims | null {
  const jwt = decodeJwt(idToken);
  if (!jwt) return null;
  const { payload } = jwt;
  const sub = asString(payload.sub);
  if (!sub) return null;
  let aud: string[] = [];
  if (Array.isArray(payload.aud)) aud = payload.aud.filter((a): a is string => typeof a === 'string');
  else if (typeof payload.aud === 'string') aud = [payload.aud];
  const tenantId = asString(payload.tenant_id) ?? asString(payload.tid);
  const expiresAt = asNumber(payload.exp);
  return {
    sub,
    iss: asString(payload.iss),
    aud,
    name: asString(payload.name),
    email: asString(payload.email),
    emailVerified: typeof payload.email_verified === 'boolean' ? payload.email_verified : undefined,
    tenantId,
    nonce: asString(payload.nonce),
    issuedAt: asNumber(payload.iat),
    expiresAt,
  };
}

/** Epoch milliseconds of the ID token's `exp`, when readable. */
export function idTokenExpiresAtMs(idToken: string): number | undefined {
  const claims = decodeIdTokenClaims(idToken);
  return claims?.expiresAt !== undefined ? claims.expiresAt * 1000 : undefined;
}
