import Foundation
#if canImport(AuthenticationServices)
import AuthenticationServices
#endif

// Sign in with Apple from the platform's own sheet ("native"), as an app on
// iOS and macOS should offer it.
//
//   ASAuthorizationController -> authorizationCode
//   POST /api/v1/auth/social/apple/native
//     -> {"redirect": /oauth/authorize?...&auth_ticket=...}      known account
//     -> {"account_choice": {"state": ...}}                      first sign-in: the person chooses
//   GET <redirect> without following it -> code in the Location
//   POST /oauth/token with the code and the PKCE verifier        as for every sign-in
//
// The service - not the app - says which Apple client the code was issued
// for, and takes the identity from Apple's answer. The app's `user` object
// contributes the display name only; an address is never taken from it.
// Where the sheet cannot run, the browser flow of the same connector takes
// over (``GGIDConfig/appleSignInMode``).

/// How ``GGIDClient/signInWithApple(presentationAnchor:)`` signs in.
public enum GGIDAppleSignInMode: Sendable, Equatable {
    /// The platform's sheet, and the provider's page in the browser sheet
    /// wherever the first cannot run. The default.
    case nativeWithWebFallback
    /// The platform's sheet only. Where it cannot run the sign-in fails with
    /// ``GGIDError/socialSignInUnavailable``.
    case nativeOnly
    /// The provider's page in the browser sheet, as for every other connector.
    case webOnly
}

/// What the platform's "Sign in with Apple" sheet returned for one request.
public struct GGIDAppleSignInCredential: Sendable, Equatable {
    /// The one-time code the service exchanges for the Apple identity. It
    /// is good for a few minutes and for one request.
    public let authorizationCode: String
    /// The person's name, on the first authorization only.
    public let givenName: String?
    public let familyName: String?

    public init(authorizationCode: String, givenName: String? = nil, familyName: String? = nil) {
        self.authorizationCode = authorizationCode
        self.givenName = givenName
        self.familyName = familyName
    }
}

#if canImport(AuthenticationServices)
/// The window the platform's "Sign in with Apple" sheet attaches to.
public typealias GGIDPresentationAnchor = ASPresentationAnchor

/// The platform's "Sign in with Apple" sheet, as the SDK drives it: one
/// request, one answer. The default, ``AppleNativeAuthorizationSession``, is
/// `ASAuthorizationController`; tests and demos script one.
public protocol GGIDNativeAuthorizationSession: Sendable {
    /// Shows the sheet and resolves with what the person approved.
    ///
    /// - Throws: ``GGIDError/socialSignInCancelled`` when the person
    ///   dismissed the sheet; ``GGIDError/appleSignInUnavailable`` when it
    ///   could not be shown or did not finish.
    @MainActor
    func start(presentationAnchor: GGIDPresentationAnchor?) async throws -> GGIDAppleSignInCredential
}

/// `ASAuthorizationController`: the system's "Sign in with Apple" sheet. It
/// needs a window to attach to, which is looked up on the presenting app's
/// main actor when `presentationAnchor` is `nil`.
public struct AppleNativeAuthorizationSession: GGIDNativeAuthorizationSession {
    public init() {}

    @MainActor
    public func start(presentationAnchor: GGIDPresentationAnchor?) async throws -> GGIDAppleSignInCredential {
        try await GGIDNativeAuthorizationController().start(presentationAnchor: presentationAnchor)
    }
}

@MainActor
final class GGIDNativeAuthorizationController: NSObject, ASAuthorizationControllerDelegate, ASAuthorizationControllerPresentationContextProviding {
    private var controller: ASAuthorizationController?
    private var continuation: CheckedContinuation<GGIDAppleSignInCredential, any Error>?
    private var anchor: GGIDPresentationAnchor?

    func start(presentationAnchor: GGIDPresentationAnchor?) async throws -> GGIDAppleSignInCredential {
        let request = ASAuthorizationAppleIDProvider().createRequest()
        // The name comes with the first authorization only; the address is
        // asked for as well because the sheet shows it as one consent, but
        // the SDK sends neither: the identity is what Apple answers the
        // service with.
        request.requestedScopes = [.fullName, .email]
        let controller = ASAuthorizationController(authorizationRequests: [request])
        controller.delegate = self
        controller.presentationContextProvider = self
        anchor = presentationAnchor
        self.controller = controller
        defer { self.controller = nil }
        // Only `self` (main-actor isolated, hence Sendable) crosses into the
        // cancellation handler; the controller object stays on this actor.
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                self.continuation = continuation
                controller.performRequests()
            }
        } onCancel: {
            Task { @MainActor [weak self] in self?.finish(credential: nil, error: CancellationError()) }
        }
    }

    private func finish(credential: GGIDAppleSignInCredential?, error: (any Error)?) {
        guard let continuation else { return }
        self.continuation = nil
        if let credential {
            continuation.resume(returning: credential)
        } else {
            continuation.resume(throwing: error ?? GGIDError.appleSignInUnavailable)
        }
    }

    func authorizationController(controller: ASAuthorizationController, didCompleteWithAuthorization authorization: ASAuthorization) {
        guard let apple = authorization.credential as? ASAuthorizationAppleIDCredential,
              let code = String(data: apple.authorizationCode ?? Data(), encoding: .utf8), !code.isEmpty
        else {
            finish(credential: nil, error: GGIDError.appleSignInUnavailable)
            return
        }
        finish(credential: GGIDAppleSignInCredential(
            authorizationCode: code,
            givenName: apple.fullName?.givenName,
            familyName: apple.fullName?.familyName
        ), error: nil)
    }

    func authorizationController(controller: ASAuthorizationController, didCompleteWithError error: any Error) {
        if let error = error as? ASAuthorizationError, error.code == .canceled {
            finish(credential: nil, error: GGIDError.socialSignInCancelled)
            return
        }
        // Not a cancellation: the system could not show or finish the sheet
        // (no Apple Account on the device, a restriction, a failed request).
        finish(credential: nil, error: GGIDError.appleSignInUnavailable)
    }

    func presentationAnchor(for controller: ASAuthorizationController) -> ASPresentationAnchor {
        anchor ?? GGIDWebAuthSessionController.presentingWindow()
    }
}
#else
/// The platform's "Sign in with Apple" sheet, as the SDK drives it.
public protocol GGIDNativeAuthorizationSession: Sendable {
    func start() async throws -> GGIDAppleSignInCredential
}

/// Platforms without `AuthenticationServices` have no "Sign in with Apple"
/// sheet; ``GGIDClient/signInWithApple()`` uses the browser flow there.
public struct AppleNativeAuthorizationSession: GGIDNativeAuthorizationSession {
    public init() {}
    public func start() async throws -> GGIDAppleSignInCredential {
        throw GGIDError.appleSignInUnavailable
    }
}
#endif

/// Outcome of a Sign in with Apple.
public enum GGIDAppleSignInOutcome: Sendable {
    /// Tokens are stored; `session.accessToken` is ready to use.
    case signedIn(Session)
    /// The Apple Account belongs to no account yet. Show your own choice -
    /// create a new account, keep the anonymous one the person is signed in
    /// with, or sign in to an existing one to link it - and call
    /// ``GGIDClient/resolveAccountChoice(_:action:)``.
    case accountChoiceRequired(GGIDAccountChoice)
    /// The account to link has a second factor: collect the code and call
    /// ``GGIDClient/resolveAccountChoice(_:action:)`` again with it.
    case mfaRequired(GGIDAccountChoice)
    /// The client asks for scopes the account has not consented to yet; call
    /// ``GGIDClient/approveConsent(_:)``.
    case consentRequired(GGIDClient.ConsentRequest)
}

/// A pending account choice of a first Sign in with Apple.
public struct GGIDAccountChoice: Sendable, Equatable {
    /// The Apple Account's address, when Apple gave one. Show it so the
    /// person can tell which account they are deciding about.
    public let email: String?
    /// The name of the first authorization, when there is one.
    public let name: String?
    /// How long the service keeps the choice open.
    public let expiresIn: TimeInterval
    let state: String
    let attempt: AppleSignInAttempt
}

/// What the person chose on a ``GGIDAccountChoice``.
public enum GGIDAccountChoiceAction: Sendable, Equatable {
    /// Make a new account for the Apple Account.
    case create
    /// Link it to an existing account, after proving control of that one.
    case bind(username: String, password: String, mfaCode: String?)
    /// Keep the anonymous account the app signed the person in with, and
    /// attach the Apple Account to it - so what the person did while
    /// anonymous stays theirs. `bearer` is that anonymous user's ggid access
    /// token; it goes in the request's `Authorization` header and nothing
    /// else does, so no credentials are involved. The service answers a
    /// missing bearer, or one that is not an anonymous user's, the way it
    /// answers a wrong password (`invalidCredentials`).
    case adoptAnonymous(bearer: String)
}

/// The values of one sign-in attempt. One attempt is one call; the same
/// client, redirect URI, PKCE challenge, nonce and state end the sign-in.
struct AppleSignInAttempt: Sendable, Equatable {
    let redirectURI: String
    let verifier: String
    let challenge: String
    let state: String
    let nonce: String

    init(config: GGIDConfig) {
        redirectURI = config.socialRedirectURI ?? ""
        verifier = PKCE.verifier()
        challenge = PKCE.challenge(for: verifier)
        state = PKCE.state()
        nonce = PKCE.nonce()
    }
}

/// Thrown inside the native sign-in when the service has none: the caller
/// decides between the browser flow and reporting it.
private struct AppleNativeUnavailable: Error {}

public extension GGIDClient {
    #if canImport(AuthenticationServices)
    /// Sign in with Apple.
    ///
    /// Shows the platform's sheet, then finishes the sign-in the way the
    /// browser flow does: an authorization code for this client, exchanged
    /// with PKCE, so the session carries a refresh token. Where the sheet
    /// cannot run - no Apple Account on the device, a restriction - or the
    /// service has no native sign-in for this client, the browser flow of
    /// the same connector takes over (``GGIDConfig/appleSignInMode``).
    ///
    /// - Parameters:
    ///   - presentationAnchor: the window the sheet attaches to. `nil` uses
    ///     the app's key window.
    /// - Throws: ``GGIDError/socialSignInCancelled`` when the person
    ///   dismissed the sheet; ``GGIDError/socialSignInUnavailable`` when
    ///   neither the sheet nor the browser flow can run (no
    ///   ``GGIDConfig/socialRedirectURI``, `.nativeOnly` with no sheet);
    ///   ``GGIDError/invalidState`` when the service does not echo this
    ///   attempt's `state`; ``GGIDError/authTicketRejected`` when the code is
    ///   refused at the token endpoint; ``GGIDError/network(underlying:)``
    ///   when the service is unreachable.
    @MainActor
    func signInWithApple(presentationAnchor: GGIDPresentationAnchor? = nil) async throws -> GGIDAppleSignInOutcome {
        let session = nativeSession
        return try await appleSignIn { try await session.start(presentationAnchor: presentationAnchor) }
    }
    #else
    /// Sign in with Apple. On a platform without the system sheet it is the
    /// browser flow of the connector.
    @MainActor
    func signInWithApple() async throws -> GGIDAppleSignInOutcome {
        let session = nativeSession
        return try await appleSignIn { try await session.start() }
    }
    #endif

    /// Complete a ``GGIDAppleSignInOutcome/accountChoiceRequired(_:)`` or
    /// ``GGIDAppleSignInOutcome/mfaRequired(_:)``: post what the person
    /// chose and finish the sign-in.
    ///
    /// - Throws: ``GGIDError/invalidCredentials(remainingAttempts:)`` when
    ///   the account's password was wrong, or when `.adoptAnonymous` carries
    ///   no valid anonymous user's token; ``GGIDError/invalidMFACode`` when
    ///   its code was wrong; ``GGIDError/accountLocked(retryAfter:)`` and
    ///   ``GGIDError/rateLimited(retryAfter:)`` as the sign-in reports them;
    ///   ``GGIDError/emailTaken`` when the address belongs to an account that
    ///   has not verified it - signing in to that account links the two;
    ///   ``GGIDError/socialSignInFailed(code:description:)`` with
    ///   `already_linked` when the Apple Account is linked to another
    ///   account, and with `password_not_set` when the `.bind` names an
    ///   account that has no password; ``GGIDError/invalidState`` when the
    ///   choice expired.
    func resolveAccountChoice(_ choice: GGIDAccountChoice, action: GGIDAccountChoiceAction) async throws -> GGIDAppleSignInOutcome {
        var body: [String: Any] = ["state": choice.state]
        // `.adoptAnonymous` proves who is choosing with the anonymous user's
        // own token instead of credentials; the other actions send no bearer,
        // and neither carries the SDK's stored session.
        var bearer: String?
        switch action {
        case .create:
            body["action"] = "create"
        case .bind(let username, let password, let mfaCode):
            body["action"] = "bind"
            body["username"] = username
            body["password"] = password
            if let mfaCode { body["mfa_code"] = mfaCode }
        case .adoptAnonymous(let token):
            body["action"] = "adopt"
            bearer = token
        }
        let response = try await api.postJSON(config.socialProvisionURL, json: body, bearer: bearer)
        let json = JSONValue.object(response.body)
        if response.status == 403, json["mfa_required"] as? Bool == true {
            return .mfaRequired(choice)
        }
        guard response.status == 200,
              let redirect = json["redirect"] as? String, !redirect.isEmpty
        else {
            if response.status == 401, case .adoptAnonymous = action {
                // No bearer, or one that is not an anonymous user's. The
                // service refuses it as it refuses a wrong password; a
                // gateway that stops it earlier answers 401 in its own
                // words, which reads the same here.
                throw GGIDError.invalidCredentials(remainingAttempts: nil)
            }
            throw Self.accountChoiceError(response)
        }
        return try await followAppleRedirect(redirect, attempt: choice.attempt)
    }
}

extension GGIDClient {
    /// The sheet, then the service; the browser flow wherever the sheet
    /// cannot run and the configuration allows it.
    @MainActor
    func appleSignIn(sheet: () async throws -> GGIDAppleSignInCredential) async throws -> GGIDAppleSignInOutcome {
        if config.appleSignInMode == .webOnly {
            return try await appleWebSignIn()
        }
        do {
            let credential = try await sheet()
            guard credential.authorizationCode.nonEmpty != nil else {
                throw GGIDError.appleSignInUnavailable
            }
            let attempt = AppleSignInAttempt(config: config)
            try requireSocialRedirectURI()
            return try await appleNativeFinish(credential, attempt: attempt)
        } catch is AppleNativeUnavailable {
            return try await webFallback()
        } catch let error as GGIDError where error == .appleSignInUnavailable {
            return try await webFallback()
        }
    }

    @MainActor
    private func webFallback() async throws -> GGIDAppleSignInOutcome {
        guard config.appleSignInMode == .nativeWithWebFallback else {
            throw GGIDError.socialSignInUnavailable
        }
        return try await appleWebSignIn()
    }

    func appleWebSignIn() async throws -> GGIDAppleSignInOutcome {
        let connector = GGIDSocialConnector(id: "apple", name: "Apple", provider: "apple")
        return .signedIn(try await signIn(with: connector, session: webSession))
    }

    func requireSocialRedirectURI() throws {
        guard config.socialRedirectURI?.nonEmpty != nil, config.socialRedirectScheme != nil else {
            throw GGIDError.socialSignInUnavailable
        }
    }

    /// Posts the sheet's code and reads the service's answer.
    func appleNativeFinish(_ credential: GGIDAppleSignInCredential, attempt: AppleSignInAttempt) async throws -> GGIDAppleSignInOutcome {
        var user: [String: Any] = [:]
        if let given = credential.givenName?.nonEmpty { user["first_name"] = given }
        if let family = credential.familyName?.nonEmpty { user["last_name"] = family }
        var body: [String: Any] = [
            "code": credential.authorizationCode,
            "client_id": config.clientID,
            "redirect_uri": attempt.redirectURI,
            "code_challenge": attempt.challenge,
            "code_challenge_method": "S256",
            "state": attempt.state,
            "nonce": attempt.nonce,
        ]
        if !user.isEmpty { body["user"] = user }
        if !config.scopeString.isEmpty { body["scope"] = config.scopeString }

        let response = try await api.postJSON(config.appleNativeSignInURL, json: body)
        let json = JSONValue.object(response.body)
        if Self.appleNativeUnavailable(response, json: json) {
            throw AppleNativeUnavailable()
        }
        guard response.status == 200, response.isJSON else {
            if let error = GGIDError.common(response) { throw error }
            let info = APIErrorInfo(json: json)
            switch info.errorCode {
            case "invalid_code":
                // The sheet's code expired or was used: it cannot be retried
                // with this code, the sheet has to be shown again.
                throw GGIDError.socialSignInFailed(code: "invalid_code", description: nil)
            default:
                throw GGIDError.invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text)
            }
        }
        if let redirect = json["redirect"] as? String, !redirect.isEmpty {
            return try await followAppleRedirect(redirect, attempt: attempt)
        }
        if let choice = json["account_choice"] as? [String: Any], let state = choice["state"] as? String, !state.isEmpty {
            return .accountChoiceRequired(GGIDAccountChoice(
                email: choice["email"] as? String,
                name: choice["name"] as? String,
                expiresIn: TimeInterval(JSONValue.int(choice, "expires_in") ?? 0),
                state: state,
                attempt: attempt
            ))
        }
        throw GGIDError.invalidResponse
    }

    /// The answers that mean "no native Sign in with Apple here": a service
    /// built before the endpoint (404, or the redirect it gives when it
    /// takes the POST for the browser flow's start), or a tenant that did
    /// not register this app's client, or a provider that has none.
    static func appleNativeUnavailable(_ response: HTTPResponse, json: [String: Any]) -> Bool {
        let code = json["error_code"] as? String
        return switch response.status {
        case 300...399, 404, 405:
            true
        case 403:
            code == "native_not_enabled"
        case 400:
            code == "invalid_request" && (json["error"] as? String)?.localizedCaseInsensitiveContains("no native sign-in") == true
        default:
            false
        }
    }

    /// The continuation every sign-in shares: the authorize endpoint's
    /// redirect carries the code, exchanged with the attempt's verifier.
    func followAppleRedirect(_ redirect: String, attempt: AppleSignInAttempt) async throws -> GGIDAppleSignInOutcome {
        guard let url = URL(string: redirect, relativeTo: config.issuer)?.absoluteURL else {
            throw GGIDError.invalidResponse
        }
        let response = try await api.get(url, followRedirects: false)
        switch Self.parseAuthorize(
            response,
            fallbackState: attempt.state,
            verifier: attempt.verifier,
            redirectURI: attempt.redirectURI,
            issuer: config.issuer,
            defaultScopes: config.scopes
        ) {
        case .code(let code, let returnedState):
            guard returnedState == attempt.state else {
                throw GGIDError.invalidState
            }
            return .signedIn(try await exchangeCode(
                code,
                verifier: attempt.verifier,
                redirectURI: attempt.redirectURI,
                expectedNonce: attempt.nonce,
                signInProvider: "apple"
            ))
        case .consentRequired(var consent):
            // The session the approval stores still comes from Apple.
            consent.signInProvider = "apple"
            if config.automaticallyApproveConsent {
                return .signedIn(try await approveConsent(consent))
            }
            return .consentRequired(consent)
        case .ticketRejected:
            throw GGIDError.authTicketRejected
        case .failed(let error):
            throw error
        }
    }

    /// The provision endpoint's answer, as an error. Its body is
    /// `{"error": message, "error_code": code}` (+ `mfa_required`).
    static func accountChoiceError(_ response: HTTPResponse) -> GGIDError {
        if let error = GGIDError.common(response) {
            return error
        }
        let json = JSONValue.object(response.body)
        let info = APIErrorInfo(json: json)
        let retryAfter = response.retryAfterSeconds
        return switch info.errorCode {
        case "invalid_credentials": .invalidCredentials(remainingAttempts: nil)
        case "invalid_mfa": .invalidMFACode
        case "account_locked": .accountLocked(retryAfter: retryAfter)
        case "rate_limited": .rateLimited(retryAfter: retryAfter)
        case "email_taken": .emailTaken
        case "already_linked": .socialSignInFailed(code: "already_linked", description: nil)
        case "password_not_set": .socialSignInFailed(code: "password_not_set", description: nil)
        case "invalid_state": .invalidState
        default: .invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text)
        }
    }
}
