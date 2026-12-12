import Foundation

/// Lenient access to JSON bodies. The ggid services answer with slightly
/// different envelopes (OAuth `{"error":"invalid_grant","error_description":…}`,
/// API `{"error":{"code","message","request_id"}}`, plain objects), so every
/// body is read through `JSONSerialization` and probed field by field. These
/// dictionaries never leave the function that parsed them.
enum JSONValue {
    static func object(_ data: Data) -> [String: Any] {
        guard !data.isEmpty,
              let object = try? JSONSerialization.jsonObject(with: data),
              let dictionary = object as? [String: Any]
        else { return [:] }
        return dictionary
    }

    static func int(_ json: [String: Any], _ key: String) -> Int? {
        (json[key] as? NSNumber)?.intValue
    }

    static func bool(_ json: [String: Any], _ key: String) -> Bool? {
        guard let number = json[key] as? NSNumber else { return nil }
        // NSNumber toll-free-bridges from Bool; only 0 / 1 count as booleans.
        switch number.intValue {
        case 0: return false
        case 1: return true
        default: return nil
        }
    }

    static func string(_ json: [String: Any], _ key: String) -> String? {
        json[key] as? String
    }
}

/// The error fields of a response, whichever envelope they arrived in.
struct APIErrorInfo {
    /// `error` when it is a string (OAuth) or `error.code` (API envelope).
    var code: String?
    /// `error.message` (API / gateway envelope).
    var message: String?
    /// `error_description` (OAuth).
    var description: String?
    /// Correlation id for support.
    var requestID: String?
    /// `error_code`: the stable code the social sign-in answers put beside
    /// the message, where `error` is the message itself.
    var errorCode: String?

    init(json: [String: Any]) {
        errorCode = json["error_code"] as? String
        if let text = json["error"] as? String {
            code = text
        } else if let envelope = json["error"] as? [String: Any] {
            code = envelope["code"] as? String
            message = envelope["message"] as? String
            if let id = envelope["request_id"] as? String { requestID = id }
        }
        if let text = json["error_description"] as? String { description = text }
        if requestID == nil, let id = json["request_id"] as? String { requestID = id }
    }

    /// Message and description joined, for matching and for `invalidRequest`.
    var text: String {
        [message, description].compactMap { $0 }.joined(separator: ". ")
    }

    func mentions(_ keyword: String) -> Bool {
        text.localizedCaseInsensitiveContains(keyword)
    }
}

/// Response of the token endpoint (`expires_in` is read as a number or a
/// numeric string; some deployments emit the string form).
struct TokenResponse: Decodable {
    let accessToken: String
    let tokenType: String?
    let expiresIn: Int
    let refreshToken: String?
    let idToken: String?
    let scope: String?

    private enum CodingKeys: String, CodingKey {
        case accessToken = "access_token"
        case tokenType = "token_type"
        case expiresIn = "expires_in"
        case refreshToken = "refresh_token"
        case idToken = "id_token"
        case scope
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        accessToken = try container.decode(String.self, forKey: .accessToken)
        tokenType = try container.decodeIfPresent(String.self, forKey: .tokenType)
        if let number = try? container.decode(Int.self, forKey: .expiresIn) {
            expiresIn = number
        } else if let text = try? container.decode(String.self, forKey: .expiresIn), let number = Int(text) {
            expiresIn = number
        } else {
            expiresIn = 0
        }
        refreshToken = try container.decodeIfPresent(String.self, forKey: .refreshToken)
        idToken = try container.decodeIfPresent(String.self, forKey: .idToken)
        scope = try container.decodeIfPresent(String.self, forKey: .scope)
    }
}

extension String {
    /// The string itself unless empty or whitespace-only.
    var nonEmpty: String? {
        trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : self
    }
}
