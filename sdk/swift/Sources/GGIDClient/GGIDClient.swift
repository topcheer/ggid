import Foundation

/// Native client for ggid end-user authentication.
///
/// No browser, web view or `ASWebAuthenticationSession` is involved: every
/// step is an HTTPS request made by the app itself, so the SDK drives custom
/// native login and registration screens.
///
/// ```swift
/// let config = GGIDConfig(
///     issuer: URL(string: "https://auth.ggid.dev")!,
///     clientID: "gcid_…", tenantID: "…",
///     flow: .authorizationCode(redirectURI: "com.example.app:/oauth/callback")
/// )
/// let client = try GGIDClient(config: config)
///
/// switch try await client.signIn(username: "ada", password: "••••••••") {
/// case .signedIn(let session):            // session.accessToken
/// case .mfaRequired(let challenge):       // ask for a code, then verifyMFA(challenge, code:)
/// case .consentRequired(let consent):     // show scopes, then approveConsent(consent)
/// case .passwordChangeRequired(let id):   // route to your password-change screen
/// }
/// ```
///
/// Sessions are persisted in the Keychain (``KeychainSessionStore``) or in a
/// store you provide. All methods are nonisolated and safe to call from any
/// actor; the session store serializes concurrent refreshes.
public struct GGIDClient: Sendable {
    public static let version = "0.1.0"

    static var userAgent: String {
        "ggid-swift-sdk/\(version)"
    }

    public let config: GGIDConfig
    let api: APIClient
    let store: SessionStoring
    let refreshLock: SingleFlight
    /// The platform's "Sign in with Apple" sheet (``signInWithApple``).
    let nativeSession: any GGIDNativeAuthorizationSession
    /// The browser sheet the connector flows open, and where
    /// ``signInWithApple`` falls back to when the platform's sheet cannot run.
    let webSession: any GGIDWebAuthenticationSession

    /// - Parameters:
    ///   - sessionStore: where the session lives between launches. Defaults to
    ///     a Keychain item scoped to `clientID.tenantID`.
    ///   - transport: the HTTP layer; tests inject a scripted one.
    ///   - nativeAuthorizationSession: the platform's "Sign in with Apple"
    ///     sheet. Defaults to `ASAuthorizationController`; tests inject a
    ///     scripted one.
    ///   - webAuthenticationSession: the browser sheet ``signInWithApple``
    ///     falls back to. Defaults to `ASWebAuthenticationSession`.
    /// - Throws: ``GGIDError/invalidConfiguration(_:)`` when `config` cannot work.
    public init(
        config: GGIDConfig,
        sessionStore: SessionStoring? = nil,
        transport: HTTPTransport = URLSessionTransport(),
        nativeAuthorizationSession: (any GGIDNativeAuthorizationSession)? = nil,
        webAuthenticationSession: (any GGIDWebAuthenticationSession)? = nil
    ) throws {
        let problems = config.validate()
        guard problems.isEmpty else {
            throw GGIDError.invalidConfiguration(problems.joined(separator: "; "))
        }
        self.config = config
        api = APIClient(config: config, transport: transport)
        store = sessionStore ?? KeychainSessionStore(account: "\(config.clientID).\(config.tenantID)")
        refreshLock = SingleFlight()
        nativeSession = nativeAuthorizationSession ?? AppleNativeAuthorizationSession()
        webSession = webAuthenticationSession ?? AppleWebAuthenticationSession()
    }

    /// Outcome of a sign-in attempt (or of ``verifyMFA(_:code:)`` /
    /// ``approveConsent(_:)``'s predecessors).
    public enum SignInResult: Sendable, Equatable {
        /// Tokens are stored; `session.accessToken` is ready to use.
        case signedIn(Session)
        /// The account needs a second factor: collect a code and call ``verifyMFA(_:code:)``.
        case mfaRequired(MFAChallenge)
        /// The client asks for scopes the user has not consented to yet.
        /// Either call ``approveConsent(_:)`` or show `consent.consentURL`'s
        /// details in your own UI and then call it.
        case consentRequired(ConsentRequest)
        /// The server wants the password changed before issuing tokens
        /// (verify answered `must_change_password: true`).
        case passwordChangeRequired(userID: String)
    }

    /// Second-factor step of a sign-in. Pass it back with the code; the SDK
    /// re-verifies the credentials together with the code, like the hosted
    /// login page does.
    public struct MFAChallenge: Sendable, Equatable {
        /// The username the user typed.
        public let username: String
        /// `true` when the server reported the account has no second factor
        /// enrolled yet and asks it to be enrolled now.
        public let enrollmentRequired: Bool
        /// Method names reported by the server (e.g. `["totp"]`), when any.
        public let methods: [String]
        let password: String
    }

    /// A pending consent screen. `consentURL` is the authorization endpoint
    /// with the consent parameters; approving it completes the sign-in.
    public struct ConsentRequest: Sendable, Equatable {
        public let consentURL: URL
        public let clientID: String?
        public let clientName: String?
        public let requestedScopes: [String]
        let state: String
        let verifier: String
        let redirectURI: String
        /// Where the sign-in comes from ("apple" for a Sign in with Apple),
        /// kept for the session the approval stores.
        var signInProvider: String? = nil
    }

    /// Sign in with username and password, following ``SignInFlow``.
    public func signIn(username: String, password: String) async throws -> SignInResult {
        switch config.flow {
        case .authorizationCode:
            switch try await verify(username: username, password: password, mfaCode: nil) {
            case .ticket(let ticket):
                return try await authorizationCodeSignIn(ticket: ticket)
            case .mfaRequired:
                return .mfaRequired(MFAChallenge(username: username, enrollmentRequired: false, methods: ["totp"], password: password))
            case .passwordChangeRequired(let userID):
                return .passwordChangeRequired(userID: userID)
            case .failed(let error):
                throw error
            }
        case .passwordGrant:
            switch try await passwordGrant(username: username, password: password, mfaCode: nil) {
            case .session(let session):
                return .signedIn(session)
            case .mfaRequired(let enrollmentRequired):
                return .mfaRequired(MFAChallenge(username: username, enrollmentRequired: enrollmentRequired, methods: ["totp"], password: password))
            case .failed(let error):
                throw error
            }
        }
    }

    /// Complete a sign-in that answered ``SignInResult/mfaRequired(_:)``.
    public func verifyMFA(_ challenge: MFAChallenge, code: String) async throws -> SignInResult {
        switch config.flow {
        case .authorizationCode:
            switch try await verify(username: challenge.username, password: challenge.password, mfaCode: code) {
            case .ticket(let ticket):
                return try await authorizationCodeSignIn(ticket: ticket)
            case .mfaRequired:
                throw GGIDError.invalidMFACode
            case .passwordChangeRequired(let userID):
                return .passwordChangeRequired(userID: userID)
            case .failed(let error):
                throw error
            }
        case .passwordGrant:
            switch try await passwordGrant(username: challenge.username, password: challenge.password, mfaCode: code) {
            case .session(let session):
                return .signedIn(session)
            case .mfaRequired:
                throw GGIDError.invalidMFACode
            case .failed(let error):
                throw error
            }
        }
    }

    /// The session currently stored for this client and tenant, if any.
    public func currentSession() -> Session? {
        loadMatchingSession()
    }

    /// Create an account (`POST /api/v1/auth/register`). Returns the new
    /// user id. Whether registration is open at all is a tenant setting; the
    /// server answers `registrationDisabled` / `emailDomainNotAllowed` /
    /// `alreadyExists` / `weakPassword` as applicable.
    public func signUp(username: String, email: String, password: String) async throws -> String {
        let response = try await api.postJSON(
            config.endpoints.register,
            json: ["username": username, "email": email, "password": password, "tenant_id": config.tenantID]
        )
        return try Self.parseRegister(response)
    }

    /// The signed-in user's profile (`GET /api/v1/oauth/userinfo`), using -
    /// and if necessary refreshing - the stored session.
    ///
    /// A session created by a social sign-in holds an auth-service token the
    /// OAuth userinfo endpoint does not accept; for those the profile comes
    /// from `GET /api/v1/auth/me` instead.
    public func userProfile() async throws -> UserProfile {
        let session = try await validSession()
        let response = try await api.get(config.endpoints.userinfo, bearer: session.accessToken)
        if response.status == 200, let profile = UserProfile(json: JSONValue.object(response.body)) {
            return profile
        }
        // A social session carries the auth service's own JWT, which the
        // userinfo endpoint rejects; the profile then comes from /auth/me.
        if session.signInProvider != nil, response.status == 200 || response.status == 401 || response.status == 403 {
            return try await authServiceProfile(bearer: session.accessToken)
        }
        if let error = GGIDError.common(response) {
            throw error
        }
        if response.status == 401 {
            store.clearSession()
            throw GGIDError.sessionExpired
        }
        throw GGIDError.invalidResponse
    }

    /// `GET /api/v1/auth/me` - `user_id` / `username` / `email` / `tenant_id`.
    func authServiceProfile(bearer: String) async throws -> UserProfile {
        let response = try await api.get(config.authMeURL, bearer: bearer)
        let json = JSONValue.object(response.body)
        guard response.status == 200,
              let userID = (json["user_id"] as? String)?.nonEmpty
        else {
            if let error = GGIDError.common(response) {
                throw error
            }
            if response.status == 401 {
                store.clearSession()
                throw GGIDError.sessionExpired
            }
            throw GGIDError.invalidResponse
        }
        let username = json["username"] as? String
        return UserProfile(
            subject: userID,
            name: username,
            email: json["email"] as? String,
            emailVerified: nil,
            preferredUsername: username,
            tenantID: (json["tenant_id"] as? String) ?? config.tenantID
        )
    }

    static func parseRegister(_ response: HTTPResponse) throws -> String {
        let json = JSONValue.object(response.body)
        let info = APIErrorInfo(json: json)
        switch response.status {
        case 200, 201:
            return (json["user_id"] as? String) ?? (json["id"] as? String) ?? ""
        case 400:
            throw info.mentions("password") ? GGIDError.weakPassword : .invalidInput(message: info.text)
        case 403:
            throw info.mentions("domain") ? GGIDError.emailDomainNotAllowed : .registrationDisabled
        case 409:
            throw GGIDError.alreadyExists
        case 422:
            throw GGIDError.invalidInput(message: info.text)
        default:
            if let error = GGIDError.common(response) {
                throw error
            }
            throw GGIDError.invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text)
        }
    }
}
