import CryptoKit
import Foundation

/// RFC 7636 (PKCE S256) and the random values the flows need. Uses the
/// system's cryptographically secure generator; no third-party code.
enum PKCE {
    /// 64 random bytes, base64url without padding (86 characters, within the
    /// RFC 7636 §4.1 range of 43..128).
    static func verifier() -> String {
        base64URL(Data(randomBytes(64)))
    }

    /// `BASE64URL-ENCODE(SHA256(ASCII(code_verifier)))`.
    static func challenge(for verifier: String) -> String {
        base64URL(Data(SHA256.hash(data: Data(verifier.utf8))))
    }

    /// 32-character opaque `state` (CSRF binding of the authorization response).
    static func state() -> String {
        base64URL(Data(randomBytes(24)))
    }

    /// 32-character OIDC `nonce`.
    static func nonce() -> String {
        base64URL(Data(randomBytes(24)))
    }

    static func randomBytes(_ count: Int) -> [UInt8] {
        var generator = SystemRandomNumberGenerator()
        return (0..<count).map { _ in UInt8.random(in: .min ... .max, using: &generator) }
    }

    static func base64URL(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    static func base64URLDecode(_ string: String) -> Data? {
        var base64 = string
            .replacingOccurrences(of: "-", with: "+")
            .replacingOccurrences(of: "_", with: "/")
        while base64.count % 4 != 0 {
            base64.append("=")
        }
        return Data(base64Encoded: base64)
    }
}
