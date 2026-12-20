/**
 * RFC 7636 (PKCE S256) and the random values the flows need (`PKCE.swift`).
 * Randomness and hashing go through `GGIDCrypto`, so tests script both.
 */

import { utf8Encode } from './base64url';
import { GGIDCrypto } from './types';

/** 64 random bytes -> 86 base64url characters: inside RFC 7636 §4.1's 43..128. */
export function generateVerifier(crypto: GGIDCrypto): string {
  return crypto.base64url(crypto.randomBytes(64));
}

/** `BASE64URL-ENCODE(SHA256(ASCII(code_verifier)))`. */
export function challengeFor(crypto: GGIDCrypto, verifier: string): string {
  return crypto.base64url(crypto.sha256(utf8Encode(verifier)));
}

/** 32-character opaque `state` (CSRF binding of the authorization response). */
export function generateState(crypto: GGIDCrypto): string {
  return crypto.base64url(crypto.randomBytes(24));
}

/** 32-character OIDC `nonce`. */
export function generateNonce(crypto: GGIDCrypto): string {
  return crypto.base64url(crypto.randomBytes(24));
}

/** What the server accepts for a public client's `code_verifier`. */
export const VERIFIER_PATTERN = /^[A-Za-z0-9\-._~]{43,128}$/;

export interface SignInAttempt {
  redirectUri: string;
  verifier: string;
  challenge: string;
  state: string;
  nonce: string;
  /** Provider slug when a social connector started the sign-in. */
  provider?: string;
}

/** The values of one sign-in attempt: one attempt is one call. */
export function createAttempt(crypto: GGIDCrypto, redirectUri: string, provider?: string): SignInAttempt {
  const verifier = generateVerifier(crypto);
  return {
    redirectUri,
    verifier,
    challenge: challengeFor(crypto, verifier),
    state: generateState(crypto),
    nonce: generateNonce(crypto),
    provider,
  };
}
