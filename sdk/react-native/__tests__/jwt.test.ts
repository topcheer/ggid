import { decodeIdTokenClaims, decodeJwt, idTokenExpiresAtMs } from '../src/jwt';
import { makeIdToken } from './helpers';

describe('jwt decode (no verification, no atob)', () => {
  it('splits header / payload / signature and decodes the payload', () => {
    const token = makeIdToken({ sub: 'user-1', nonce: 'n-1', exp: 1_900_000_000, iat: 1_899_999_000 });
    const jwt = decodeJwt(token);
    expect(jwt?.header).toEqual({ alg: 'RS256', typ: 'JWT' });
    expect(jwt?.payload.sub).toBe('user-1');
    expect(jwt?.signature).toBe('c2lnbmF0dXJl');
  });

  it('reads the ID token claims: aud as string or list, tenant_id/tid, email_verified, exp', () => {
    const claims = decodeIdTokenClaims(
      makeIdToken({ sub: 'u', aud: 'client-123', tenant_id: 'tenant-1', email: 'a@b.c', email_verified: true, exp: 42, nonce: 'n' }),
    );
    expect(claims).toEqual({
      sub: 'u',
      aud: ['client-123'],
      tenantId: 'tenant-1',
      email: 'a@b.c',
      emailVerified: true,
      expiresAt: 42,
      nonce: 'n',
      iss: undefined,
      name: undefined,
      issuedAt: undefined,
    });
    expect(decodeIdTokenClaims(makeIdToken({ sub: 'u', aud: ['a', 'b'], tid: 't2' }))?.aud).toEqual(['a', 'b']);
    expect(decodeIdTokenClaims(makeIdToken({ sub: 'u', tid: 't2' }))?.tenantId).toBe('t2');
    expect(decodeIdTokenClaims(makeIdToken({ sub: 'u', email_verified: 'false' }))?.emailVerified).toBeUndefined();
  });

  it('returns null for a non-JWT, a non-JSON payload or a payload without sub', () => {
    expect(decodeJwt('not-a-jwt')).toBeNull();
    expect(decodeJwt('a.!!!.c')).toBeNull();
    expect(decodeIdTokenClaims(makeIdToken({ name: 'no sub' }))).toBeNull();
    expect(decodeIdTokenClaims('')).toBeNull();
  });

  it('handles unicode payloads', () => {
    expect(decodeIdTokenClaims(makeIdToken({ sub: 'u', name: 'Zoë 世界' }))?.name).toBe('Zoë 世界');
  });

  it('idTokenExpiresAtMs is exp in milliseconds or undefined', () => {
    expect(idTokenExpiresAtMs(makeIdToken({ sub: 'u', exp: 1_900_000_000 }))).toBe(1_900_000_000_000);
    expect(idTokenExpiresAtMs(makeIdToken({ sub: 'u' }))).toBeUndefined();
  });
});
