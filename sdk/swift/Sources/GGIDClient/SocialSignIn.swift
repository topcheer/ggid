import Foundation
#if canImport(AuthenticationServices)
import AuthenticationServices
#endif

// Social / federated sign-in ("Continue with Apple", Google, Microsoft,
// GitHub, GitLab or a tenant's own SSO connector).
//
// Unlike the credential flows this one needs a browser. It is an authorization
// code + PKCE sign-in whose credential step happens at the provider:
//
//   GET /api/v1/auth/social/{provider}?client_id=…&redirect_uri=…&code_challenge=…&state=…&nonce=…
//     -> 302 provider authorization page
//     -> 302 /api/v1/auth/social/{provider}/callback?code=…&state=…
//     -> (the service hands the verified identity to /oauth/authorize)
//     -> 302 <app deep link>?code=…&state=…
//
// then `POST /oauth/token` with the code and the PKCE verifier, exactly like
// the password flow. The session therefore carries a refresh token.
// ``GGIDConfig/socialRedirectURI`` has to be registered for the client, as any
// other redirect URI.
//
// A service that has not deployed that flow ignores `client_id` and ends with
// an access token in the URL fragment instead. ``GGIDClient/completeSocialSignIn(_:request:)``
// still turns such a callback into a session (without a refresh token), and
// ``GGIDClient/socialSignInURL(for:)`` with ``GGIDClient/session(fromSocialCallback:)``
// stay for apps that want exactly that legacy hand-off.
//
// The SDK reads the tenant's enabled connectors so the app can render exactly
// the options the tenant offers, and opens the flow in the system browser
// sheet (`ASWebAuthenticationSession`) or in anything that implements
// ``GGIDWebAuthenticationSession``.

/// Provider kinds the SDK can name and draw. Every other connector a tenant
/// configured (an enterprise OIDC / SAML provider) is `enterprise`.
public enum GGIDSocialProvider: String, Sendable, Hashable, CaseIterable {
    case apple, google, microsoft, github, gitlab
    case enterprise

    /// Normalizes a connector slug. Tenant connectors may carry a suffix
    /// (`apple-vc`, `google_workspace`); the family is what matters.
    public init(provider: String) {
        let slug = provider.lowercased()
            .split(whereSeparator: { $0 == "-" || $0 == "_" || $0 == "." })
            .first.map(String.init) ?? provider.lowercased()
        switch slug {
        case "apple": self = .apple
        case "google": self = .google
        case "microsoft": self = .microsoft
        case "github": self = .github
        case "gitlab": self = .gitlab
        default: self = .enterprise
        }
    }

    /// `true` on iOS and macOS, where "Sign in with Apple" exists.
    public static var isApplePlatform: Bool {
        #if os(iOS) || os(macOS) || os(visionOS) || os(tvOS) || os(watchOS)
        true
        #else
        false
        #endif
    }

    /// Whether the provider's page can be offered on this platform. Sign in
    /// with Apple is only offered on Apple devices; everything else everywhere.
    public var isAvailable: Bool {
        self != .apple || Self.isApplePlatform
    }

    /// Brand colors are fixed; only the Apple mark follows the appearance.
    public var displayName: String {
        switch self {
        case .apple: "Apple"
        case .google: "Google"
        case .microsoft: "Microsoft"
        case .github: "GitHub"
        case .gitlab: "GitLab"
        case .enterprise: "SSO"
        }
    }
}

/// A sign-in connector the tenant enabled, as listed by
/// ``GGIDClient/socialConnectors()``.
public struct GGIDSocialConnector: Codable, Sendable, Hashable, Identifiable {
    /// Connector record id (tenant-configured connectors) or the slug.
    public let id: String
    /// Display name; may be a custom name such as "Acme Okta".
    public let name: String
    /// Provider slug (`apple`, `google`, `okta`, ...).
    public let provider: String
    public let icon: String?
    /// Whether this app's own OAuth client may sign in with this connector
    /// from the system's own sheet. Only `apple` has such a sign-in. The
    /// field is present only for a listing that named the client
    /// (``GGIDClient/socialConnectors(clientID:)``); an older service, or a
    /// listing with no client named, sends none, and nil reads as false.
    public let native: Bool?

    public init(id: String, name: String, provider: String, icon: String? = nil, native: Bool? = nil) {
        self.id = id
        self.name = name
        self.provider = provider
        self.icon = icon
        self.native = native
    }

    /// The provider family this connector belongs to.
    public var kind: GGIDSocialProvider {
        GGIDSocialProvider(provider: provider)
    }

    /// `name` when the service sent one, the brand name otherwise.
    public var displayName: String {
        name.nonEmpty ?? kind.displayName
    }
}

/// A social sign-in prepared by ``GGIDClient/socialSignInRequest(for:)``:
/// the URL that starts it and the values its callback is checked against.
/// One value is one sign-in attempt.
public struct SocialSignInRequest: Sendable {
    /// The URL that starts the sign-in. Open it in a browser.
    public let url: URL
    /// The scheme the browser has to come back to (`callbackURLScheme` of
    /// `ASWebAuthenticationSession`).
    public let callbackURLScheme: String

    let provider: String
    let redirectURI: String
    let verifier: String
    let state: String
    let nonce: String
}

/// Opens a URL in a browser-like UI and resolves with the first URL that
/// uses `callbackURLScheme`. The default, ``AppleWebAuthenticationSession``,
/// is the system sign-in sheet; tests and demos script one.
public protocol GGIDWebAuthenticationSession: Sendable {
    func start(_ url: URL, callbackURLScheme: String) async throws -> URL
}

#if canImport(AuthenticationServices)
/// `ASWebAuthenticationSession`: a Safari-like sheet whose cookies are not
/// shared with the user's browser. The sheet needs a window to attach to,
/// which is looked up on the presenting app's main actor.
public struct AppleWebAuthenticationSession: GGIDWebAuthenticationSession {
    public init() {}

    public func start(_ url: URL, callbackURLScheme: String) async throws -> URL {
        try await GGIDWebAuthSessionController().start(url, callbackURLScheme: callbackURLScheme)
    }
}

@MainActor
final class GGIDWebAuthSessionController: NSObject, ASWebAuthenticationPresentationContextProviding {
    private var session: ASWebAuthenticationSession?
    private var continuation: CheckedContinuation<URL, any Error>?

    func start(_ url: URL, callbackURLScheme: String) async throws -> URL {
        let session = ASWebAuthenticationSession(url: url, callbackURLScheme: callbackURLScheme) { [weak self] callbackURL, error in
            // The completion handler runs off the main actor; hop back to it.
            Task { @MainActor in self?.finish(callbackURL: callbackURL, error: error) }
        }
        session.presentationContextProvider = self
        // Share the browser's cookies: a user who is already signed in to the
        // provider gets the one-tap experience instead of a fresh login.
        session.prefersEphemeralWebBrowserSession = false
        self.session = session
        defer { self.session = nil }
        // Only `self` (main-actor isolated, hence Sendable) crosses into the
        // cancellation handlers; the session object stays on this actor.
        return try await withTaskCancellationHandler {
            try await waitUntilFinished()
        } onCancel: {
            Task { @MainActor [weak self] in self?.session?.cancel() }
        }
    }

    /// Suspends until the sheet returns a callback URL, is cancelled by the
    /// user (`canceledLogin`) or by the calling task.
    private func waitUntilFinished() async throws -> URL {
        guard let session else { throw GGIDError.socialSignInUnavailable }
        return try await withCheckedThrowingContinuation { continuation in
            self.continuation = continuation
            if !session.start() {
                finish(callbackURL: nil, error: GGIDError.socialSignInUnavailable)
            }
        }
    }

    private func finish(callbackURL: URL?, error: (any Error)?) {
        guard let continuation else { return }
        self.continuation = nil
        if let callbackURL {
            continuation.resume(returning: callbackURL)
        } else if let error = error as? ASWebAuthenticationSessionError, error.code == .canceledLogin {
            continuation.resume(throwing: GGIDError.socialSignInCancelled)
        } else {
            continuation.resume(throwing: error ?? GGIDError.socialSignInFailed(code: nil, description: nil))
        }
    }

    func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor {
        Self.presentingWindow()
    }

    #if canImport(UIKit)
    static func presentingWindow() -> ASPresentationAnchor {
        let windows = UIApplication.shared.connectedScenes
            .compactMap { $0 as? UIWindowScene }
            .flatMap(\.windows)
        return windows.first { $0.isKeyWindow } ?? windows.first ?? UIWindow(frame: .zero)
    }
    #elseif canImport(AppKit)
    static func presentingWindow() -> ASPresentationAnchor {
        if let key = NSApp.keyWindow { return key }
        return NSApp.windows.first { $0.isVisible } ?? NSApp.windows.first
            ?? NSWindow(contentRect: .zero, styleMask: [.borderless], backing: .buffered, defer: false)
    }
    #else
    static func presentingWindow() -> ASPresentationAnchor {
        ASPresentationAnchor()
    }
    #endif
}
#else
/// Platforms without `AuthenticationServices`: social sign-in through the
/// system sheet is unavailable; apps bring their own session there.
public struct AppleWebAuthenticationSession: GGIDWebAuthenticationSession {
    public init() {}
    public func start(_ url: URL, callbackURLScheme: String) async throws -> URL {
        throw GGIDError.socialSignInUnavailable
    }
}
#endif

public extension GGIDClient {
    /// The tenant's enabled sign-in connectors (`GET /api/v1/auth/social/connectors`).
    /// The list is what the hosted login page offers; render these and
    /// nothing else, so options appear only when the tenant configured them.
    func socialConnectors() async throws -> [GGIDSocialConnector] {
        let response = try await api.get(config.socialConnectorsURL)
        return try Self.parseSocialConnectors(response)
    }

    /// The same listing, asked for one OAuth client - the app's own
    /// (`client_id`). Each connector then carries ``GGIDSocialConnector/native``:
    /// whether that client may sign in with it from the system's own sheet.
    /// Only the client asking is answered. An app shows its native sign-in
    /// button when its `apple` connector reads `true`.
    func socialConnectors(clientID: String) async throws -> [GGIDSocialConnector] {
        var parts = URLComponents(url: config.socialConnectorsURL, resolvingAgainstBaseURL: false)
        parts?.queryItems = [URLQueryItem(name: "client_id", value: clientID)]
        guard let url = parts?.url else {
            throw GGIDError.invalidConfiguration("social sign-in URL cannot be built from the issuer")
        }
        return try Self.parseSocialConnectors(try await api.get(url))
    }

    /// A social sign-in prepared for the browser: the URL that starts it and
    /// the values its callback is checked against. One request is one sign-in
    /// attempt - build a new one for every attempt.
    func socialSignInRequest(for connector: GGIDSocialConnector) throws -> SocialSignInRequest {
        guard let redirectURI = config.socialRedirectURI?.nonEmpty else {
            throw GGIDError.socialSignInUnavailable
        }
        guard let scheme = config.socialRedirectScheme else {
            throw GGIDError.socialSignInUnavailable
        }
        guard var components = URLComponents(
            url: config.socialAuthorizeURL.appendingPathComponent(connector.provider),
            resolvingAgainstBaseURL: false
        ) else {
            throw GGIDError.invalidConfiguration("social sign-in URL cannot be built from the issuer")
        }
        let verifier = PKCE.verifier()
        let state = PKCE.state()
        let nonce = PKCE.nonce()
        var items = [
            URLQueryItem(name: "redirect_uri", value: redirectURI),
            URLQueryItem(name: "tenant_id", value: config.tenantID),
            URLQueryItem(name: "client_id", value: config.clientID),
            URLQueryItem(name: "code_challenge", value: PKCE.challenge(for: verifier)),
            URLQueryItem(name: "code_challenge_method", value: "S256"),
        ]
        if !config.scopeString.isEmpty {
            items.append(URLQueryItem(name: "scope", value: config.scopeString))
        }
        items += [
            URLQueryItem(name: "state", value: state),
            URLQueryItem(name: "nonce", value: nonce),
        ]
        components.queryItems = items
        guard let url = components.url else {
            throw GGIDError.invalidConfiguration("social sign-in URL cannot carry a query")
        }
        return SocialSignInRequest(
            url: url,
            callbackURLScheme: scheme,
            provider: connector.provider,
            redirectURI: redirectURI,
            verifier: verifier,
            state: state,
            nonce: nonce
        )
    }

    /// Sign in with a connector: opens `session` on the provider's page,
    /// waits for the callback, exchanges the code it carries and stores the
    /// session it yields.
    ///
    /// - Throws: ``GGIDError/socialSignInUnavailable`` when the configuration
    ///   has no ``GGIDConfig/socialRedirectURI``; ``GGIDError/socialSignInCancelled``
    ///   when the user dismissed the provider's page;
    ///   ``GGIDError/socialSignInFailed(code:description:)`` when the provider
    ///   refused; ``GGIDError/invalidState`` when the callback does not echo
    ///   this request's `state`; ``GGIDError/invalidResponse`` when it carries
    ///   neither a code nor a token; ``GGIDError/authTicketRejected`` when the
    ///   service rejects the code at the token endpoint;
    ///   ``GGIDError/network(underlying:)`` when the service is unreachable.
    func signIn(
        with connector: GGIDSocialConnector,
        session: any GGIDWebAuthenticationSession = AppleWebAuthenticationSession()
    ) async throws -> Session {
        let request = try socialSignInRequest(for: connector)
        let callback = try await session.start(request.url, callbackURLScheme: request.callbackURLScheme)
        return try await completeSocialSignIn(callback, request: request)
    }

    /// Completes a social sign-in the app opened itself: pass the URL the app
    /// received from its URL handler together with the request it opened. The
    /// session is stored before it is returned.
    ///
    /// A callback from a service without the authorization-code social flow
    /// carries the access token in the fragment; it is accepted as well, and
    /// the session then has no refresh token.
    func completeSocialSignIn(_ url: URL, request: SocialSignInRequest) async throws -> Session {
        let components = URLComponents(string: url.absoluteString)
        if let fragment = components?.fragment, !fragment.isEmpty {
            let legacy = try self.session(fromSocialCallback: url)
            try store.saveSession(legacy)
            return legacy
        }
        var query: [String: String] = [:]
        for item in components?.queryItems ?? [] {
            query[item.name] = item.value ?? ""
        }
        if let error = query["error"] {
            throw GGIDError.socialSignInFailed(code: error, description: query["error_description"])
        }
        guard let code = query["code"], !code.isEmpty else {
            throw GGIDError.invalidResponse
        }
        guard query["state"] == request.state else {
            throw GGIDError.invalidState
        }
        return try await exchangeCode(
            code,
            verifier: request.verifier,
            redirectURI: request.redirectURI,
            expectedNonce: request.nonce,
            signInProvider: request.provider
        )
    }

    /// URL that starts a connector's sign-in in the legacy form: without
    /// `client_id` the service answers 302 to the provider and, after the
    /// provider's callback, redirects to ``GGIDConfig/socialRedirectURI`` with
    /// an access token in the fragment (no refresh token, and the service only
    /// accepts an allowlisted https destination). Prefer
    /// ``GGIDClient/socialSignInRequest(for:)`` with
    /// ``GGIDClient/completeSocialSignIn(_:request:)``, which gets a session
    /// with a refresh token.
    func socialSignInURL(for connector: GGIDSocialConnector) throws -> URL {
        guard let redirectURI = config.socialRedirectURI?.nonEmpty else {
            throw GGIDError.socialSignInUnavailable
        }
        guard var components = URLComponents(
            url: config.socialAuthorizeURL.appendingPathComponent(connector.provider),
            resolvingAgainstBaseURL: false
        ) else {
            throw GGIDError.invalidConfiguration("social sign-in URL cannot be built from the issuer")
        }
        components.queryItems = [
            URLQueryItem(name: "redirect_uri", value: redirectURI),
            URLQueryItem(name: "tenant_id", value: config.tenantID),
        ]
        guard let url = components.url else {
            throw GGIDError.invalidConfiguration("social sign-in URL cannot carry a query")
        }
        return url
    }

    /// Turns a legacy callback URL into a session (access token in the
    /// fragment, no refresh token). Public for apps that opened the legacy
    /// ``GGIDClient/socialSignInURL(for:)`` themselves: hand over the URL the
    /// app received from its URL handler. The session is not stored here.
    func session(fromSocialCallback url: URL) throws -> Session {
        guard let fragment = URLComponents(string: url.absoluteString)?.fragment?
            .removingPercentEncoding ?? URLComponents(string: url.absoluteString)?.fragment
        else { throw GGIDError.invalidResponse }
        var values: [String: String] = [:]
        for pair in fragment.split(separator: "&") {
            let parts = pair.split(separator: "=", maxSplits: 1).map(String.init)
            guard let key = parts.first else { continue }
            values[key] = parts.count > 1 ? (parts[1].removingPercentEncoding ?? parts[1]) : ""
        }
        if let error = values["error"] {
            throw GGIDError.socialSignInFailed(code: error, description: values["error_description"])
        }
        guard let token = values["access_token"]?.nonEmpty else {
            throw GGIDError.invalidResponse
        }
        // The token is an auth-service JWT: its `exp` is the session's end.
        let expiresAt = IDTokenClaims.decode(from: token)?.expiresAt ?? Date().addingTimeInterval(3600)
        return Session(
            accessToken: token,
            refreshToken: nil,
            idToken: nil,
            expiresAt: expiresAt,
            scope: nil,
            clientID: config.clientID,
            tenantID: config.tenantID,
            signInProvider: values["provider"]?.nonEmpty ?? "social"
        )
    }

    static func parseSocialConnectors(_ response: HTTPResponse) throws -> [GGIDSocialConnector] {
        guard response.status == 200 else {
            if let error = GGIDError.common(response) {
                throw error
            }
            throw GGIDError.invalidRequest(description: "HTTP \(response.status)")
        }
        do {
            // The server answers {"connectors": [...]}. A bare array is
            // read as well, so that a deployment answering that way is no
            // error. The parser used to accept the bare array only - which
            // no server sends - so the list never decoded.
            struct ConnectorList: Decodable {
                let connectors: [GGIDSocialConnector]
            }
            if let list = try? JSONDecoder().decode(ConnectorList.self, from: response.body) {
                return list.connectors
            }
            return try JSONDecoder().decode([GGIDSocialConnector].self, from: response.body)
        } catch {
            throw GGIDError.invalidResponse
        }
    }
}
