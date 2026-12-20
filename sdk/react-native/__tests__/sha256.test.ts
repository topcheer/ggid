import { sha256 } from '../src/sha256';
import { bytesToBase64url, utf8Encode } from '../src/base64url';

const hex = (bytes: Uint8Array): string => Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');

/** The runtime's own SHA-256 (webcrypto) is the oracle; typed structurally - the SDK has no DOM lib. */
interface RuntimeCrypto {
  getRandomValues<T extends Uint8Array>(array: T): T;
  subtle: { digest(algorithm: string, data: ArrayBufferView): Promise<ArrayBuffer> };
}
const runtimeCrypto = (globalThis as unknown as { crypto: RuntimeCrypto }).crypto;

async function oracle(input: Uint8Array): Promise<string> {
  const digest = await runtimeCrypto.subtle.digest('SHA-256', input);
  return hex(new Uint8Array(digest));
}

const random = (count: number): Uint8Array => runtimeCrypto.getRandomValues(new Uint8Array(count));

describe('sha256', () => {
  it('matches the FIPS 180-4 test vectors', () => {
    expect(hex(sha256(utf8Encode('')))).toBe('e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
    expect(hex(sha256(utf8Encode('abc')))).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
    expect(hex(sha256(utf8Encode('abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq')))).toBe(
      '248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1',
    );
    expect(hex(sha256(utf8Encode('a'.repeat(1_000_000))))).toBe(
      'cdc76e5c9914fb9281a1c7e284d73e67f1809a48a497200e046d39ccc7112cd0',
    );
  });

  it('matches webcrypto for every length around the block boundaries', async () => {
    for (let length = 0; length <= 140; length += 1) {
      const input = random(length);
      expect(hex(sha256(input))).toBe(await oracle(input));
    }
  });

  it('reproduces the RFC 7636 example challenge', () => {
    // verifier dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk -> E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM
    const verifier = 'dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk';
    expect(bytesToBase64url(sha256(utf8Encode(verifier)))).toBe('E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM');
  });
});
