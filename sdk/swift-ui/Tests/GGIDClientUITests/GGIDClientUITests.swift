import Foundation
import XCTest
import GGIDClient
import GGIDTheme
@testable import GGIDClientUI

// MARK: - Test doubles

/// Minimal scripted transport for the UI model tests.
private final class UIScriptedTransport: HTTPTransport, @unchecked Sendable {
    private let lock = NSLock()
    private var responses: [HTTPResponse]
    private(set) var requests: [HTTPRequest] = []

    init(_ responses: [HTTPResponse]) {
        self.responses = responses
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        try lock.withLock {
            requests.append(request)
            guard !responses.isEmpty else {
                throw GGIDError.network(underlying: URLError(.notConnectedToInternet))
            }
            return responses.removeFirst()
        }
    }
}

private func uiJSON(_ object: Any, status: Int = 200) -> HTTPResponse {
    HTTPResponse(status: status, headers: ["Content-Type": "application/json"], body: try! JSONSerialization.data(withJSONObject: object))
}

private let uiIssuer = URL(string: "https://auth.example.test")!

private func uiConfig(social: String? = "virtualcourt://oauth/callback") -> GGIDConfig {
    var config = GGIDConfig(
        issuer: uiIssuer, clientID: "gcid_vc", tenantID: "11111111-1111-1111-1111-111111111111",
        flow: .authorizationCode(redirectURI: "com.example.app:/callback")
    )
    config.socialRedirectURI = social
    return config
}

private let appleConnector = GGIDSocialConnector(id: "apple", name: "Apple", provider: "apple")
private let googleConnector = GGIDSocialConnector(id: "g", name: "Google", provider: "google")
private let oktaConnector = GGIDSocialConnector(id: "c-okta", name: "Acme Okta", provider: "okta")

// MARK: - Theme

final class GGIDThemeTests: XCTestCase {
    func testBuiltInThemesAreCompleteAndDistinct() throws {
        let themes = GGIDTheme.builtIn
        XCTAssertGreaterThanOrEqual(themes.count, 5)
        XCTAssertEqual(Set(themes.map(\.id)).count, themes.count, "theme ids are persistence keys and must be unique")
        for theme in themes {
            XCTAssertFalse(theme.displayName.isEmpty)
            XCTAssertFalse(theme.brand.name.isEmpty)
            XCTAssertNotNil(theme.brand.mark.monogramText ?? theme.brand.mark.symbolName)
            XCTAssertNotEqual(theme.palette.accent, theme.palette.onAccent, "\(theme.id): accent and onAccent must contrast")
            XCTAssertNotEqual(theme.palette.background, theme.palette.surface, "\(theme.id): cards need a surface of their own")
        }
    }

    func testThemeSurvivesARoundTripThroughJSON() throws {
        for theme in GGIDTheme.builtIn {
            let data = try theme.encoded()
            let decoded = try GGIDTheme.decode(data)
            XCTAssertEqual(decoded.id, theme.id)
            XCTAssertEqual(decoded.palette, theme.palette)
            XCTAssertEqual(decoded.typography, theme.typography)
            XCTAssertEqual(decoded.metrics, theme.metrics)
            XCTAssertEqual(decoded.brand, theme.brand)
        }
    }

    func testJSONThemeWithoutBrandGetsTheDefaultBrand() throws {
        let minimal = try GGIDTheme.decode(
            try GGIDTheme.custom(id: "x", displayName: "X", palette: GGIDTheme.ocean.palette, brand: GGIDBrand(name: "", tagline: "", mark: .shield)).encoded()
        )
        XCTAssertEqual(minimal.brand.name, "GGID")
    }

    @MainActor
    func testControllerPersistsTheSelectionAndAppearance() throws {
        let defaults = UserDefaults(suiteName: "ggid.theme.tests.\(UUID().uuidString)")!
        let controller = GGIDThemeController(defaults: defaults, persistenceKey: "test.theme")
        XCTAssertEqual(controller.selectedID, GGIDTheme.builtIn[0].id)

        controller.select(GGIDTheme.aurora.id)
        controller.appearance = .dark
        XCTAssertEqual(controller.theme.id, "aurora")
        XCTAssertEqual(controller.theme.appearance, .dark)

        // A fresh controller on the same defaults restores the choice.
        let restored = GGIDThemeController(defaults: defaults, persistenceKey: "test.theme")
        XCTAssertEqual(restored.selectedID, "aurora")
        XCTAssertEqual(restored.appearance, .dark)
    }

    @MainActor
    func testControllerInstallsThemesFromJSONAndSelectsThem() throws {
        let defaults = UserDefaults(suiteName: "ggid.theme.tests.\(UUID().uuidString)")!
        let controller = GGIDThemeController(defaults: defaults, persistenceKey: nil)
        let json = try GGIDTheme.custom(id: "firma", displayName: "Firma", palette: GGIDTheme.sandstone.palette, brand: GGIDBrand(name: "Firma", tagline: "", mark: .monogram("F"))).encoded()
        let installed = try controller.install(jsonData: json)
        XCTAssertEqual(installed.id, "firma")
        XCTAssertEqual(controller.selectedID, "firma")
        XCTAssertEqual(controller.themes.count, GGIDTheme.builtIn.count + 1)
    }

    @MainActor
    func testBrandOverridesApplyToEveryTheme() {
        let brand = GGIDBrand(name: "VirtualCourt", tagline: "Court, securely.", mark: .scales)
        let controller = GGIDThemeController(themes: [.virtualCourt, .noir], brand: brand, persistenceKey: nil)
        XCTAssertTrue(controller.themes.allSatisfy { $0.brand == brand })
    }
}

// MARK: - Strings

final class GGIDAuthStringsTests: XCTestCase {
    func testEveryErrorProducesAMessage() {
        let strings = GGIDAuthStrings.english
        let errors: [GGIDError] = [
            .invalidCredentials(remainingAttempts: 2), .invalidMFACode, .accountLocked(retryAfter: 90), .rateLimited(retryAfter: 5),
            .authTicketRejected, .invalidState, .clientRejected, .invalidRequest(description: "no"),
            .invalidConfiguration("cfg"), .sessionExpired, .registrationDisabled, .emailDomainNotAllowed, .alreadyExists,
            .weakPassword, .invalidInput(message: "bad"), .featureUnavailable("x"), .invalidResponse,
            .serverError(status: 503, requestID: "req-1"), .network(underlying: URLError(.badURL)), .storage(underlying: URLError(.badURL)),
            .socialSignInUnavailable, .socialSignInCancelled, .socialSignInFailed(code: "access_denied", description: nil),
        ]
        for error in errors {
            let message = strings.message(for: error)
            XCTAssertFalse(message.message.isEmpty, "no text for \(error)")
        }
        XCTAssertEqual(strings.message(for: .socialSignInFailed(code: "access_denied", description: nil)).message, "The provider refused the sign-in (access_denied).")
        XCTAssertEqual(strings.message(for: .socialSignInFailed(code: "server_error", description: "IdP down")).message, "IdP down")
        XCTAssertEqual(strings.message(for: .invalidCredentials(remainingAttempts: 3)).message, "\(strings.genericError) 3 attempts left.")
    }

    func testSignInOptionTitles() {
        let strings = GGIDAuthStrings.english
        XCTAssertEqual(strings.signInOptionTitle(provider: .apple), "Sign in with Apple", "Apple's button wording is fixed")
        XCTAssertEqual(strings.signInOptionTitle(provider: .google), "Continue with Google")
        XCTAssertEqual(strings.signInOptionTitle(provider: .enterprise, connectorName: "Acme Okta"), "Acme Okta")
        XCTAssertEqual(strings.signInOptionTitle(provider: .enterprise), "Single sign-on")
        XCTAssertEqual(GGIDAuthStrings.zhHans.signInOptionTitle(provider: .google), "通过 Google 继续")
    }

    func testScopeLabelsFallBackToTheScope() {
        XCTAssertEqual(GGIDAuthStrings.english.scopeLabel("email"), "Read your email address")
        XCTAssertEqual(GGIDAuthStrings.english.scopeLabel("documents:write"), "documents:write", "unknown scopes stay visible")
        XCTAssertEqual(GGIDAuthStrings.zhHans.scopeLabel("offline_access"), "在会话之间保持登录")
    }

    func testBothPresetsCoverTheNewStrings() {
        for strings in [GGIDAuthStrings.english, .zhHans] {
            XCTAssertFalse(strings.orContinueWith.isEmpty)
            XCTAssertFalse(strings.passkeyButton.isEmpty)
            XCTAssertFalse(strings.accountCreated.isEmpty)
            XCTAssertTrue(strings.continueWith.contains("%@"))
            XCTAssertTrue(strings.socialFailed.contains("%@"))
            XCTAssertFalse(strings.scopeLabels["openid"]?.isEmpty ?? true)
        }
    }

    func testCountdownFormatting() {
        XCTAssertEqual(GGIDAuthStrings.countdown(nil), "0:00")
        XCTAssertEqual(GGIDAuthStrings.countdown(59.2), "1:00")
        XCTAssertEqual(GGIDAuthStrings.countdown(125), "2:05")
    }
}

// MARK: - Sign-in options

@MainActor
final class GGIDSignInOptionsModelTests: XCTestCase {
    override func setUp() async throws {
        GGIDSignInOptionsModel.clearCache()
    }

    func testOptionsStayEmptyWhenSocialSignInIsOff() async {
        let transport = UIScriptedTransport([])
        let client = try! GGIDClient(config: uiConfig(social: nil), sessionStore: InMemorySessionStore(), transport: transport)
        let model = GGIDSignInOptionsModel()
        await model.load(from: client)
        XCTAssertTrue(model.isLoaded)
        XCTAssertTrue(model.options.isEmpty)
        XCTAssertTrue(transport.requests.isEmpty, "no request without a redirect URI")
    }

    func testOptionsRenderOnlyWhatTheTenantOffers() async {
        let transport = UIScriptedTransport([uiJSON([
            ["id": "apple", "name": "Apple", "provider": "apple"],
            ["id": "g", "name": "Google", "provider": "google"],
            ["id": "c-okta", "name": "Acme Okta", "provider": "okta"],
        ])])
        let client = try! GGIDClient(config: uiConfig(), sessionStore: InMemorySessionStore(), transport: transport)
        let model = GGIDSignInOptionsModel(passkeyEnabled: true)
        await model.load(from: client)

        XCTAssertEqual(model.options, [.passkey, .social(appleConnector), .social(googleConnector), .social(oktaConnector)])
        XCTAssertEqual(model.options.map(\.id), ["passkey", "apple", "google", "okta"], "option ids are the URL slugs")
        XCTAssertEqual(model.options.map(\.provider), [nil, .apple, .google, .enterprise], "enterprise connectors map to the SSO kind")
        XCTAssertNil(model.loadError)
    }

    func testAppleIsHiddenWhereItDoesNotExist() async {
        let model = GGIDSignInOptionsModel()
        model.replace(connectors: [appleConnector, googleConnector])
        XCTAssertEqual(model.options.count, 2)
        model.appleAvailable = false
        XCTAssertEqual(model.options, [.social(googleConnector)])
    }

    func testConnectorsAreCachedPerIssuerAndTenant() async {
        let first = UIScriptedTransport([uiJSON([["id": "g", "name": "Google", "provider": "google"]])])
        let client = try! GGIDClient(config: uiConfig(), sessionStore: InMemorySessionStore(), transport: first)
        let model = GGIDSignInOptionsModel()
        await model.load(from: client)

        // A second load with an empty transport would fail if it hit the network.
        let second = UIScriptedTransport([])
        let sameClient = try! GGIDClient(config: uiConfig(), sessionStore: InMemorySessionStore(), transport: second)
        let other = GGIDSignInOptionsModel()
        await other.load(from: sameClient)
        XCTAssertEqual(other.options, [.social(googleConnector)])
        XCTAssertTrue(second.requests.isEmpty, "served from cache")
    }

    func testLoadFailuresAreQuiet() async {
        let client = try! GGIDClient(config: uiConfig(), sessionStore: InMemorySessionStore(), transport: UIScriptedTransport([]))
        let model = GGIDSignInOptionsModel()
        await model.load(from: client)
        XCTAssertTrue(model.isLoaded)
        XCTAssertTrue(model.options.isEmpty)
        if case .network = model.loadError {} else { XCTFail("expected a network error, got \(String(describing: model.loadError))") }
    }
}

// MARK: - Auth controller

@MainActor
final class GGIDAuthControllerTests: XCTestCase {
    private func makeController(responder: @escaping @Sendable (HTTPRequest) -> HTTPResponse, session: Session? = nil) -> (GGIDAuthController, ResponderTransport) {
        let transport = ResponderTransport(responder: responder)
        let client = try! GGIDClient(
            config: uiConfig(), sessionStore: InMemorySessionStore(initialSession: session), transport: transport
        )
        return (GGIDAuthController(client: client, options: GGIDSignInOptionsModel()), transport)
    }

    /// Answers every request from one responder; unexpected requests fail loudly.
    private final class ResponderTransport: HTTPTransport, @unchecked Sendable {
        private let lock = NSLock()
        private let respond: @Sendable (HTTPRequest) -> HTTPResponse
        private(set) var requests: [HTTPRequest] = []

        init(responder: @escaping @Sendable (HTTPRequest) -> HTTPResponse) {
            respond = responder
        }

        func send(_ request: HTTPRequest) async throws -> HTTPResponse {
            lock.withLock {
                requests.append(request)
                return respond(request)
            }
        }
    }

    private nonisolated func authCodeResponses(access: String = "access-1") -> @Sendable (HTTPRequest) -> HTTPResponse {
        let token = fakeToken
        return { request in
            switch (request.method, request.url.path) {
            case ("POST", "/api/v1/auth/verify"):
                return uiJSON(["auth_ticket": "ticket-1"])
            case ("GET", "/oauth/authorize"):
                let query = URLComponents(url: request.url, resolvingAgainstBaseURL: false)?.queryItems ?? []
                let state = query.first { $0.name == "state" }?.value ?? ""
                return HTTPResponse(status: 302, headers: ["Location": "com.example.app:/callback?code=code-1&state=\(state)"], body: Data())
            case ("POST", "/oauth/token"):
                return uiJSON(["access_token": access, "token_type": "Bearer", "expires_in": 900, "refresh_token": "r-1", "id_token": token])
            case ("GET", "/api/v1/oauth/userinfo"):
                return uiJSON(["sub": "u-1", "name": "Ada Lovelace", "email": "ada@example.test", "email_verified": true, "preferred_username": "ada"])
            case ("POST", "/api/v1/auth/register"):
                return uiJSON(["user_id": "u-new"], status: 201)
            case ("POST", "/oauth/revoke"):
                return uiJSON(["status": "token revoked"])
            default:
                return uiJSON(["error": ["code": "unexpected", "message": "unexpected \(request.method) \(request.url.path)"]], status: 500)
            }
        }
    }

    private nonisolated var fakeToken: String {
        let header = Data("\"a\"".utf8).base64EncodedString()
        let payload = Data("{\"sub\":\"u-1\"}".utf8).base64EncodedString()
        return "\(header).\(payload).sig"
    }

    func testCredentialSignInEndsOnTheProfileScreen() async {
        let (controller, _) = makeController(responder: authCodeResponses())
        await controller.appear()
        XCTAssertEqual(controller.screen, .signIn)

        controller.username = "ada"
        controller.password = "secret"
        await controller.signIn()

        XCTAssertEqual(controller.screen, .signedIn)
        XCTAssertNil(controller.message)
        XCTAssertEqual(controller.password, "", "the password never lingers in the controller")
        XCTAssertEqual(controller.profile?.name, "Ada Lovelace")
        XCTAssertTrue(controller.isSignedIn)
    }

    func testInvalidCredentialsShowABannerAndStayOnTheForm() async {
        let (controller, _) = makeController(responder: { _ in
            uiJSON(["error": ["code": "invalid_credentials", "message": "nope"], "remaining_attempts": 2], status: 401)
        })
        controller.username = "ada"
        controller.password = "wrong"
        await controller.signIn()
        XCTAssertEqual(controller.screen, .signIn)
        XCTAssertEqual(controller.message?.message, "\(controller.strings.genericError) 2 attempts left.")
        XCTAssertEqual(controller.message?.style, .error)
    }

    func testSocialOptionStoresTheSessionWithoutCredentials() async {
        let token = fakeToken
        let callback = URL(string: "virtualcourt://oauth/callback#access_token=\(token)&provider=google")!
        let opened = OpenSchemeSpy()
        let (controller, transport) = makeController(responder: { _ in
            uiJSON(["user_id": "u-1", "username": "ada", "email": "ada@example.test", "tenant_id": "t"])
        })
        controller.options.replace(connectors: [appleConnector, googleConnector])
        XCTAssertEqual(controller.options.options, [.social(appleConnector), .social(googleConnector)])
        controller.webAuthenticationSession = InlineWebSession(callback: callback) { opened.record($0) }

        await controller.signIn(with: .social(googleConnector))

        XCTAssertEqual(opened.value, "virtualcourt")
        XCTAssertEqual(controller.screen, .signedIn, "a social sign-in lands on the profile")
        XCTAssertTrue(controller.isSignedIn)
        XCTAssertEqual(controller.optionInProgress, nil)
        XCTAssertEqual(controller.profile?.subject, "u-1")
        XCTAssertEqual(transport.requests.map(\.url.path), ["/api/v1/oauth/userinfo", "/api/v1/auth/me"])
        XCTAssertEqual(controller.client.currentSession()?.signInProvider, "google")
    }

    func testCancelledSocialSignInShowsAnInfoBanner() async {
        let (controller, _) = makeController(responder: { _ in uiJSON([:]) })
        controller.options.replace(connectors: [appleConnector])
        controller.webAuthenticationSession = InlineWebSession(error: GGIDError.socialSignInCancelled)
        await controller.signIn(with: .social(appleConnector))
        XCTAssertEqual(controller.screen, .signIn)
        XCTAssertEqual(controller.message?.message, controller.strings.socialCancelled)
        XCTAssertFalse(controller.isSignedIn)
    }

    func testPasskeyOptionWithoutAHandlerExplainsItself() async {
        let (controller, _) = makeController(responder: { _ in uiJSON([:]) })
        controller.options.passkeyEnabled = true
        await controller.signIn(with: .passkey)
        XCTAssertEqual(controller.optionInProgress, nil)
        XCTAssertEqual(controller.message?.message, controller.strings.passkeyUnavailable)
        XCTAssertEqual(controller.message?.style, .info)
    }

    func testSignUpReturnsToTheFormWithANotice() async {
        let (controller, transport) = makeController(responder: authCodeResponses())
        controller.showSignUp()
        XCTAssertEqual(controller.screen, .signUp)
        controller.username = "ada"
        controller.email = "ada@example.test"
        controller.signUpPassword = "long-enough-pass"
        await controller.signUp()
        XCTAssertEqual(controller.screen, .signIn)
        XCTAssertEqual(controller.message?.message, controller.strings.accountCreated)
        XCTAssertEqual(controller.message?.style, .success)
        XCTAssertTrue(transport.requests.contains { $0.url.path == "/api/v1/auth/register" })
    }

    func testSignOutClearsTheScreen() async {
        let session = Session(
            accessToken: "a", refreshToken: nil, idToken: nil, expiresAt: Date().addingTimeInterval(3600),
            scope: nil, clientID: "gcid_vc", tenantID: "11111111-1111-1111-1111-111111111111"
        )
        let (controller, _) = makeController(responder: { _ in uiJSON([:]) }, session: session)
        await controller.appear()
        XCTAssertEqual(controller.screen, .signedIn)
        await controller.signOut()
        XCTAssertEqual(controller.screen, .signIn)
        XCTAssertFalse(controller.isSignedIn)
        XCTAssertEqual(controller.message?.message, controller.strings.signedOutNotice)
    }

    private final class InlineWebSession: GGIDWebAuthenticationSession, @unchecked Sendable {
        let callback: URL?
        let error: (any Error)?
        let onOpen: (String) -> Void

        init(callback: URL, onOpen: @escaping (String) -> Void = { _ in }) {
            self.callback = callback
            self.error = nil
            self.onOpen = onOpen
        }

        init(error: any Error) {
            self.callback = nil
            self.error = error
            self.onOpen = { _ in }
        }

        func start(_ url: URL, callbackURLScheme: String) async throws -> URL {
            onOpen(callbackURLScheme)
            if let error { throw error }
            return callback!
        }
    }
}

/// Lock-protected slot for a value a test closure records off the main actor.
private final class OpenSchemeSpy: @unchecked Sendable {
    private let lock = NSLock()
    private var storage: String?

    func record(_ value: String) {
        lock.withLock { storage = value }
    }

    var value: String? {
        lock.withLock { storage }
    }
}
