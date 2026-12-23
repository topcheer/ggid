import Foundation
#if canImport(AuthenticationServices)
import AuthenticationServices
#endif

// Account deletion (the app stores require an app to offer it).
//
//   POST /api/v1/auth/account/delete   {"confirm": "DELETE", "password": ...}
//   POST /api/v1/auth/account/delete   {"confirm": "DELETE", "apple_code": ..., "client_id": ...}
//
// The second form is for an account that a social sign-in made and that has
// no password: the person proves they own it the way they signed in, by
// approving the platform's sheet once more. The service exchanges the code
// and deletes only when the Apple Account is the account's own. The stored
// session is cleared when the account is gone.

public extension GGIDClient {
    #if canImport(AuthenticationServices)
    /// Deletes the signed-in account. For an account that signs in with
    /// Apple and has no password: shows the platform's sheet once more and
    /// proves ownership with the code it returns.
    ///
    /// The stored session is cleared once the account is deleted.
    ///
    /// - Parameters:
    ///   - presentationAnchor: the window the sheet attaches to. `nil` uses
    ///     the app's key window.
    /// - Throws: ``GGIDError/socialSignInCancelled`` when the person
    ///   dismissed the sheet; ``GGIDError/socialSignInFailed(code:description:)``
    ///   with `apple_verification_failed` when the Apple Account is not the
    ///   account's own; ``GGIDError/reauthenticationRequired`` when the
    ///   service wants a proof this call did not give; ``GGIDError/sessionExpired``
    ///   when there is no usable session.
    @MainActor
    func deleteAccount(presentationAnchor: GGIDPresentationAnchor? = nil) async throws {
        let session = nativeSession
        try await deleteAccount { try await session.start(presentationAnchor: presentationAnchor) }
    }
    #else
    /// Deletes the signed-in account, proving ownership with a fresh Sign in
    /// Apple's authorization. Platforms without the system sheet cannot run
    /// it; use ``deleteAccount(password:)`` there.
    @MainActor
    func deleteAccount() async throws {
        let session = nativeSession
        try await deleteAccount { try await session.start() }
    }
    #endif

    /// Deletes the signed-in account, proving ownership with its password.
    /// The stored session is cleared once the account is deleted.
    ///
    /// - Throws: ``GGIDError/invalidCredentials(remainingAttempts:)`` when
    ///   the password was wrong; ``GGIDError/reauthenticationRequired`` when
    ///   the account has no password (`password_not_set`) - use
    ///   ``deleteAccount(presentationAnchor:)`` for it; ``GGIDError/sessionExpired``
    ///   when there is no usable session.
    func deleteAccount(password: String) async throws {
        try await deleteAccount(proof: ["password": password])
    }

    @MainActor
    func deleteAccount(sheet: () async throws -> GGIDAppleSignInCredential) async throws {
        let credential = try await sheet()
        guard credential.authorizationCode.nonEmpty != nil else {
            throw GGIDError.appleSignInUnavailable
        }
        try await deleteAccount(proof: ["apple_code": credential.authorizationCode, "client_id": config.clientID])
    }

    func deleteAccount(proof: [String: Any]) async throws {
        let session = try await validSession()
        var body = proof
        body["confirm"] = "DELETE"
        let response = try await api.postJSON(config.accountDeleteURL, json: body, bearer: session.accessToken)
        guard response.status == 200 else {
            let error = Self.accountDeletionError(response)
            if error == .sessionExpired {
                store.clearSession()
            }
            throw error
        }
        store.clearSession()
    }
}

extension GGIDClient {
    /// The deletion endpoint's answer, as an error. It keeps the service's
    /// usual envelope and carries a stable `error_code` beside it.
    static func accountDeletionError(_ response: HTTPResponse) -> GGIDError {
        if let error = GGIDError.common(response) {
            return error
        }
        let json = JSONValue.object(response.body)
        let info = APIErrorInfo(json: json)
        // Without a stable code a 401 is about the session, not the proof.
        if response.status == 401, info.errorCode == nil {
            return .sessionExpired
        }
        return switch info.errorCode {
        case "reauthentication_required", "reauth_required", "password_not_set":
            .reauthenticationRequired
        case "password_verification_failed":
            .invalidCredentials(remainingAttempts: nil)
        case "apple_verification_failed":
            .socialSignInFailed(code: "apple_verification_failed", description: nil)
        case "invalid_code":
            .socialSignInFailed(code: "invalid_code", description: nil)
        case "native_not_enabled":
            .socialSignInUnavailable
        default:
            .invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text)
        }
    }
}
