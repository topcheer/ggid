import { bytesToBase64url, base64urlToBytes, base64urlToString, utf8Decode, utf8Encode } from '../src/base64url';
import { challengeFor, createAttempt, generateNonce, generateState, generateVerifier, VERIFIER_PATTERN } from '../src/pkce';
import { createNodeCrypto } from '../src/adapters/nodeCrypto';

const crypto = createNodeCrypto();

describe('base64url', () => {
  it('encodes bytes without padding and with the URL alphabet', () => {
    expect(bytesToBase64url(Uint8Array.from([0xfb]))).toBe('-w');
    expect(bytesToBase64url(Uint8Array.from([0xff, 0xff, 0xff]))).toBe('____');
    expect(bytesToBase64url(Uint8Array.from([0x66, 0x6f, 0x6f]))).toBe('Zm9v');
  });

  it('round trips bytes and text, with or without padding', () => {
    const bytes = Uint8Array.from([0, 1, 2, 250, 251, 252, 253, 254, 255, 10, 13]);
    expect(Array.from(base64urlToBytes(bytesToBase64url(bytes)))).toEqual(Array.from(bytes));
    expect(base64urlToString('eyJhIjoxfQ')).toBe('{"a":1}');
    expect(base64urlToString('eyJhIjoxfQ==')).toBe('{"a":1}');
    expect(utf8Decode(utf8Encode('héllo 世界 😀'))).toBe('héllo 世界 😀');
  });
});

describe('PKCE', () => {
  it('verifier is 43..128 chars of [A-Za-z0-9-._~] and 86 characters long (64 random bytes)', () => {
    const verifier = generateVerifier(crypto);
    expect(verifier).toHaveLength(86);
    expect(verifier).toMatch(VERIFIER_PATTERN);
  });

  it('S256 challenge matches the RFC 7636 appendix B vector', () => {
    // verifier: dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk
    expect(challengeFor(crypto, 'dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk')).toBe('E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM');
  });

  it('state and nonce are 32 characters, fresh on every call', () => {
    const a = generateState(crypto);
    const b = generateState(crypto);
    expect(a).toHaveLength(32);
    expect(a).toMatch(/^[A-Za-z0-9_-]{32}$/);
    expect(a).not.toBe(b);
    expect(generateNonce(crypto)).toHaveLength(32);
    const verifiers = new Set(Array.from({ length: 50 }, () => generateVerifier(crypto)));
    expect(verifiers.size).toBe(50);
  });

  it('an attempt binds redirect, verifier, challenge, state and nonce', () => {
    const attempt = createAttempt(crypto, 'gg.ai.chat:/oauth/callback', 'google');
    expect(attempt.challenge).toBe(challengeFor(crypto, attempt.verifier));
    expect(attempt.redirectUri).toBe('gg.ai.chat:/oauth/callback');
    expect(attempt.provider).toBe('google');
    expect(attempt.state).not.toBe(attempt.nonce);
  });
});
