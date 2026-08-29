/**
 * OAuth2 state parameter helpers (issue #1: login-CSRF prevention).
 * Pure functions - no React/DOM dependencies - so they are directly
 * unit-testable with node --test.
 */

/** Generate a fresh random state value for an OAuth2 authorization request. */
export function generateOAuthState(): string {
  return crypto.randomUUID();
}

/**
 * Validate the state returned on the OAuth2 callback against the value
 * generated at loginWithOAuth() time. Rejects missing values and mismatches
 * (login CSRF). Comparison is constant-time to avoid state oracle leaks.
 */
export function validateOAuthState(
  expected: string | null | undefined,
  received: string | undefined,
): boolean {
  if (!expected || !received) return false;
  if (expected.length !== received.length) return false;
  let diff = 0;
  for (let i = 0; i < expected.length; i++) {
    diff |= expected.charCodeAt(i) ^ received.charCodeAt(i);
  }
  return diff === 0;
}
