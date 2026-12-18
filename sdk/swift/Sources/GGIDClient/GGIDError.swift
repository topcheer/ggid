import Foundation

/// Errors surfaced by ``GGIDClient``.
///
/// Every case carries only what is safe to show to an end user or to log from
/// an app: an OAuth error code, a retry hint, a request id. Server internals
/// never cross this boundary; transport failures are collapsed into
/// ``network(underlying:)`` with the original error available for diagnostics
/// through ``underlyingError``.
public enum GGIDError: Error, Sendable {
    /// Username / password rejected. `remainingAttempts` is the server's
    /// brute-force counter when it reported one.
    case invalidCredentials(remainingAttempts: Int?)
    /// The MFA code (or backup code) was wrong.
    case invalidMFACode
    /// The account is locked by the brute-force guard.
    case accountLocked(retryAfter: TimeInterval?)
    /// A rate limit answered before the request reached the service.
    case rateLimited(retryAfter: TimeInterval?)
    /// The one-time sign-in ticket expired or was refused; sign in again.
    case authTicketRejected
    /// The `state` echoed by the authorization response did not match.
    case invalidState
    /// `invalid_client`: the client is unknown, disabled or not allowed.
    case clientRejected
    /// The server rejected the request; the payload is the OAuth
    /// `error_description` or the API error message.
    case invalidRequest(description: String)
    /// The SDK was configured in a way that cannot work (developer error).
    case invalidConfiguration(String)
    /// There is no stored session, or the server refused to refresh it.
    case sessionExpired
    case registrationDisabled
    case emailDomainNotAllowed
    case alreadyExists
    case weakPassword
    case invalidInput(message: String)
    /// The operation does not exist in the configured sign-in flow.
    case featureUnavailable(String)
    /// The server answered with something this SDK cannot interpret.
    case invalidResponse
    /// 5xx from the server.
    case serverError(status: Int, requestID: String?)
    /// The request did not complete at the transport level.
    case network(underlying: any Error)
    /// The session could not be persisted to secure storage.
    case storage(underlying: any Error)
    /// Social sign-in cannot run: `GGIDConfig/socialRedirectURI` is missing
    /// or malformed, or the platform has no browser sheet to open the
    /// provider's page in.
    case socialSignInUnavailable
    /// The user closed the provider's sign-in page without finishing.
    case socialSignInCancelled
    /// The provider (or the auth service) refused the sign-in. `code` is the
    /// OAuth `error` from the callback when the service sent one.
    case socialSignInFailed(code: String?, description: String?)
    /// Sign in with Apple cannot run on this device: the platform's sheet
    /// could not be shown or did not finish (no Apple Account, a
    /// restriction, a failed request). The browser flow is the alternative.
    case appleSignInUnavailable
    /// The address of the Apple Account belongs to an account that has not
    /// verified it. Signing in to that account links the two.
    case emailTaken
    /// The account can be deleted only after the person proves they own it
    /// again: with the password, or with a fresh Sign in with Apple.
    case reauthenticationRequired

    /// Stable machine-readable code, handy for analytics and support.
    public enum Code: String, Sendable {
        case invalidCredentials = "invalid_credentials"
        case invalidMFACode = "invalid_mfa_code"
        case accountLocked = "account_locked"
        case rateLimited = "rate_limited"
        case authTicketRejected = "auth_ticket_rejected"
        case invalidState = "invalid_state"
        case clientRejected = "invalid_client"
        case invalidRequest = "invalid_request"
        case invalidConfiguration = "invalid_configuration"
        case sessionExpired = "session_expired"
        case registrationDisabled = "registration_disabled"
        case emailDomainNotAllowed = "email_domain_not_allowed"
        case alreadyExists = "already_exists"
        case weakPassword = "weak_password"
        case invalidInput = "invalid_input"
        case featureUnavailable = "feature_unavailable"
        case invalidResponse = "invalid_response"
        case serverError = "server_error"
        case network = "network_error"
        case storage = "storage_error"
        case socialSignInUnavailable = "social_sign_in_unavailable"
        case socialSignInCancelled = "social_sign_in_cancelled"
        case socialSignInFailed = "social_sign_in_failed"
        case appleSignInUnavailable = "apple_sign_in_unavailable"
        case emailTaken = "email_taken"
        case reauthenticationRequired = "reauthentication_required"
    }

    public var code: Code {
        switch self {
        case .invalidCredentials: .invalidCredentials
        case .invalidMFACode: .invalidMFACode
        case .accountLocked: .accountLocked
        case .rateLimited: .rateLimited
        case .authTicketRejected: .authTicketRejected
        case .invalidState: .invalidState
        case .clientRejected: .clientRejected
        case .invalidRequest: .invalidRequest
        case .invalidConfiguration: .invalidConfiguration
        case .sessionExpired: .sessionExpired
        case .registrationDisabled: .registrationDisabled
        case .emailDomainNotAllowed: .emailDomainNotAllowed
        case .alreadyExists: .alreadyExists
        case .weakPassword: .weakPassword
        case .invalidInput: .invalidInput
        case .featureUnavailable: .featureUnavailable
        case .invalidResponse: .invalidResponse
        case .serverError: .serverError
        case .network: .network
        case .storage: .storage
        case .socialSignInUnavailable: .socialSignInUnavailable
        case .socialSignInCancelled: .socialSignInCancelled
        case .socialSignInFailed: .socialSignInFailed
        case .appleSignInUnavailable: .appleSignInUnavailable
        case .emailTaken: .emailTaken
        case .reauthenticationRequired: .reauthenticationRequired
        }
    }

    /// Seconds to wait before retrying, when the server supplied a hint.
    public var retryAfter: TimeInterval? {
        switch self {
        case .accountLocked(let retryAfter), .rateLimited(let retryAfter):
            retryAfter
        default:
            nil
        }
    }

    /// The server's correlation id for support tickets, when it sent one.
    public var requestID: String? {
        if case .serverError(_, let requestID) = self { requestID } else { nil }
    }

    /// The transport / storage error behind ``network(underlying:)`` and
    /// ``storage(underlying:)``. Never shown to end users by the SDK itself.
    public var underlyingError: (any Error)? {
        switch self {
        case .network(let underlying), .storage(let underlying): underlying
        default: nil
        }
    }

    /// Status-code driven mapping shared by every endpoint: rate limiting and
    /// server-side failures look the same everywhere.
    static func common(_ response: HTTPResponse) -> GGIDError? {
        if response.status == 429 {
            return .rateLimited(retryAfter: response.retryAfterSeconds)
        }
        if response.status >= 500 {
            let info = APIErrorInfo(json: JSONValue.object(response.body))
            return .serverError(status: response.status, requestID: info.requestID)
        }
        return nil
    }
}

extension GGIDError: Equatable {
    /// Structural equality: cases and payloads, ignoring the opaque
    /// underlying error of ``network(underlying:)`` / ``storage(underlying:)``.
    public static func == (lhs: GGIDError, rhs: GGIDError) -> Bool {
        switch (lhs, rhs) {
        case (.invalidCredentials(let l), .invalidCredentials(let r)): l == r
        case (.invalidMFACode, .invalidMFACode): true
        case (.accountLocked(let l), .accountLocked(let r)): l == r
        case (.rateLimited(let l), .rateLimited(let r)): l == r
        case (.authTicketRejected, .authTicketRejected): true
        case (.invalidState, .invalidState): true
        case (.clientRejected, .clientRejected): true
        case (.invalidRequest(let l), .invalidRequest(let r)): l == r
        case (.invalidConfiguration(let l), .invalidConfiguration(let r)): l == r
        case (.sessionExpired, .sessionExpired): true
        case (.registrationDisabled, .registrationDisabled): true
        case (.emailDomainNotAllowed, .emailDomainNotAllowed): true
        case (.alreadyExists, .alreadyExists): true
        case (.weakPassword, .weakPassword): true
        case (.invalidInput(let l), .invalidInput(let r)): l == r
        case (.featureUnavailable(let l), .featureUnavailable(let r)): l == r
        case (.invalidResponse, .invalidResponse): true
        case (.serverError(let ls, let li), .serverError(let rs, let ri)): ls == rs && li == ri
        case (.network, .network): true
        case (.storage, .storage): true
        case (.socialSignInUnavailable, .socialSignInUnavailable): true
        case (.socialSignInCancelled, .socialSignInCancelled): true
        case (.socialSignInFailed(let lc, let ld), .socialSignInFailed(let rc, let rd)): lc == rc && ld == rd
        case (.appleSignInUnavailable, .appleSignInUnavailable): true
        case (.emailTaken, .emailTaken): true
        case (.reauthenticationRequired, .reauthenticationRequired): true
        default: false
        }
    }
}

extension GGIDError: LocalizedError {
    /// A user-presentable sentence. It never includes server internals.
    public var errorDescription: String? {
        switch self {
        case .invalidCredentials:
            "Incorrect username or password."
        case .invalidMFACode:
            "The verification code is not valid."
        case .accountLocked:
            "This account is temporarily locked. Try again later."
        case .rateLimited:
            "Too many attempts. Please try again later."
        case .authTicketRejected:
            "The sign-in attempt expired. Please sign in again."
        case .invalidState:
            "The sign-in response could not be verified. Please sign in again."
        case .clientRejected:
            "This app is not authorized to sign in."
        case .invalidRequest:
            "The server rejected the request."
        case .invalidConfiguration:
            "The app's sign-in configuration is invalid."
        case .sessionExpired:
            "Your session has ended. Please sign in again."
        case .registrationDisabled:
            "Self-service registration is not available here."
        case .emailDomainNotAllowed:
            "This email address cannot be used to register."
        case .alreadyExists:
            "An account with this username or email already exists."
        case .weakPassword:
            "The password does not meet the security requirements."
        case .invalidInput(let message):
            message
        case .featureUnavailable:
            "This sign-in option is not available."
        case .invalidResponse:
            "The server returned an unexpected response."
        case .serverError:
            "The service is temporarily unavailable. Please try again."
        case .network:
            "A network problem interrupted the request."
        case .storage:
            "The session could not be saved to secure storage."
        case .socialSignInUnavailable:
            "Sign-in with this provider is not set up for this app."
        case .socialSignInCancelled:
            "The sign-in was cancelled."
        case .socialSignInFailed(let code, let description):
            description?.isEmpty == false ? description! : (code.map { "The provider refused the sign-in (\($0))." } ?? "The provider refused the sign-in.")
        case .appleSignInUnavailable:
            "Sign in with Apple is not available on this device."
        case .emailTaken:
            "An account with this email already exists. Sign in to it to link your Apple Account."
        case .reauthenticationRequired:
            "Please confirm it's you before the account is deleted."
        }
    }
}
