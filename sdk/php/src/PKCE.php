<?php
declare(strict_types=1);

namespace Ggid\Sdk;

/**
 * PKCE (Proof Key for Code Exchange) utilities — RFC 7636.
 *
 * Since the GGID OAuth server enforces PKCE S256, SDK consumers must generate
 * a code_verifier and code_challenge pair before redirecting to the authorize
 * endpoint, then send the code_verifier with the token exchange request.
 */
class PKCE
{
    /**
     * Generate a cryptographically random code_verifier (RFC 7636 §4.1).
     * Returns a base64url-encoded string (no padding), 43-128 characters.
     */
    public static function generateCodeVerifier(int $length = 64): string
    {
        return rtrim(strtr(base64_encode(random_bytes($length)), '+/', '-_'), '=');
    }

    /**
     * Derive the S256 code_challenge from a code_verifier (RFC 7636 §4.2).
     * code_challenge = BASE64URL(SHA256(code_verifier))
     */
    public static function generateCodeChallenge(string $verifier): string
    {
        return rtrim(strtr(base64_encode(hash('sha256', $verifier, true)), '+/', '-_'), '=');
    }

    /**
     * Generate a complete PKCE pair for use with the authorize URL.
     * Returns an associative array with code_verifier, code_challenge, code_challenge_method.
     *
     * @return array{code_verifier: string, code_challenge: string, code_challenge_method: string}
     */
    public static function generatePair(): array
    {
        $verifier = self::generateCodeVerifier();
        $challenge = self::generateCodeChallenge($verifier);
        return [
            'code_verifier' => $verifier,
            'code_challenge' => $challenge,
            'code_challenge_method' => 'S256',
        ];
    }
}