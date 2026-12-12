import Foundation

extension GGIDClient {
    enum PasswordGrantOutcome: Sendable {
        case session(Session)
        case mfaRequired(enrollmentRequired: Bool)
        case failed(GGIDError)
    }

    enum ParsedGrant: Sendable {
        case tokens(TokenResponse)
        case mfaRequired(enrollmentRequired: Bool)
        case failed(GGIDError)
    }

    /// `POST /oauth/token` with `grant_type=password`.
    func passwordGrant(username: String, password: String, mfaCode: String?) async throws -> PasswordGrantOutcome {
        var form = [
            "grant_type": "password",
            "username": username,
            "password": password,
            "client_id": config.clientID,
            "scope": config.scopeString,
        ]
        if let mfaCode, !mfaCode.isEmpty {
            form["mfa_code"] = mfaCode
        }
        let response = try await api.postForm(config.endpoints.token, form: form)
        switch Self.parsePasswordGrant(response, mfaCodeSupplied: mfaCode?.isEmpty == false) {
        case .tokens(let token):
            let session = makeSession(token, replacing: nil)
            try store.saveSession(session)
            return .session(session)
        case .mfaRequired(let enrollmentRequired):
            return .mfaRequired(enrollmentRequired: enrollmentRequired)
        case .failed(let error):
            return .failed(error)
        }
    }

    static func parsePasswordGrant(_ response: HTTPResponse, mfaCodeSupplied: Bool) -> ParsedGrant {
        let json = JSONValue.object(response.body)
        let info = APIErrorInfo(json: json)
        if response.status == 200 {
            if let token = try? JSONDecoder().decode(TokenResponse.self, from: response.body), !token.accessToken.isEmpty {
                return .tokens(token)
            }
            return .failed(.invalidResponse)
        }
        if info.code == "mfa_required" {
            // "mfa required by policy but no verified device": the account has
            // no factor yet and must enroll one before it can sign in.
            let enrollmentRequired = info.description?.localizedCaseInsensitiveContains("no verified device") == true
            return .mfaRequired(enrollmentRequired: enrollmentRequired)
        }
        if let error = GGIDError.common(response) {
            return .failed(error)
        }
        switch info.code {
        case "invalid_client":
            return .failed(.clientRejected)
        case "invalid_grant":
            // The server reports "invalid_grant: authentication failed" for a
            // wrong password, a wrong MFA code and - misleadingly - for a
            // client without the `password` grant type. The password was
            // already verified when the server asked for the MFA code, so a
            // failure at that step is the code's fault.
            if mfaCodeSupplied {
                return .failed(.invalidMFACode)
            }
            return .failed(.invalidCredentials(remainingAttempts: nil))
        default:
            return .failed(.invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text))
        }
    }
}
