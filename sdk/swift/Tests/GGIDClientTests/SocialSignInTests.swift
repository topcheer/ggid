import Foundation
import XCTest
@testable import GGIDClient

// Social / federated sign-in: connector discovery, the browser hand-off and
// the callback that carries the token in the URL fragment.

/// Stands in for the system browser sheet: records what it was asked to open
/// and answers with a callback URL (or an error) like the real one would.
final class ScriptedWebSession: GGIDWebAuthenticationSession, @unchecked Sendable {
    private let lock = NSLock()
    private let answer: @Sendable (URL, String) -> Result<URL, any Error>
    private(set) var opened: [(url: URL, scheme: String)] = []

    init(callback: URL) {
        answer = { _, _ in .success(callback) }
    }

    init(failing error: any Error) {
        answer = { _, _ in .failure(error) }
    }

    /// Answers with a callback derived from the URL that was opened - the
    /// `state` of a request is random, so only the opened URL carries it.
    init(callbackFor makeCallback: @escaping @Sendable (URL, String) -> URL) {
        answer = { url, scheme in .success(makeCallback(url, scheme)) }
    }

    func start(_ url: URL, callbackURLScheme: String) async throws -> URL {
        let result = lock.withLock {
            opened.append((url, callbackURLScheme))
            return answer(url, callbackURLScheme)
        }
        return try result.get()
    }
}

private let demoCallback = URL(string: "virtualcourt://oauth/callback#access_token=TOKEN&token_type=Bearer&provider=google")!

private func socialConfig(redirectURI: String? = "virtualcourt://oauth/callback") -> GGIDConfig {
    var config = makeConfig()
    config.socialRedirectURI = redirectURI
    return config
}

/// The connector list as the server sends it: {"connectors": [...]}.
private func connectorsJSON(_ items: [[String: String]]) -> HTTPResponse {
    HTTPResponse(status: 200, headers: ["Content-Type": "application/json"],
                 body: try! JSONSerialization.data(withJSONObject: ["connectors": items]))
}

final class SocialConnectorTests: XCTestCase {
    func testConnectorsAreReadFromTheTenantEndpoint() async throws {
        let transport = ScriptedTransport([
            connectorsJSON([
                ["id": "apple", "name": "Apple", "provider": "apple", "icon": "apple"],
                ["id": "c-1", "name": "Acme Okta", "provider": "okta"],
            ]),
        ])
        let client = try makeClient(transport: transport)

        let connectors = try await client.socialConnectors()

        XCTAssertEqual(connectors.map(\.provider), ["apple", "okta"])
        XCTAssertEqual(connectors[1].name, "Acme Okta")
        XCTAssertNil(connectors[1].icon)

        let request = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(request.method, "GET")
        XCTAssertEqual(request.url.path, "/api/v1/auth/social/connectors")
        XCTAssertEqual(request.headers["X-Tenant-ID"], client.config.tenantID)
        XCTAssertNil(request.headers["Authorization"], "connector discovery is pre-authentication")
    }

    // What production answered on 2026-12-10 for the default tenant.
    func testConnectorsAreReadFromTheProductionShape() async throws {
        let body = try! JSONSerialization.data(withJSONObject: [
            "connectors": [["id": "56d843b2-7d1e-4a55-9d0a-1f2e3d4c5b6a", "name": "Google", "provider": "google", "icon": "google"]],
        ])
        let client = try makeClient(transport: ScriptedTransport([
            HTTPResponse(status: 200, headers: ["Content-Type": "application/json"], body: body),
        ]))

        let connectors = try await client.socialConnectors()

        XCTAssertEqual(connectors.map(\.provider), ["google"])
        XCTAssertEqual(connectors.first?.name, "Google")
    }

    // The listing asked for the app's own client: each connector says whether
    // that client may sign in from the system sheet. Only that client is answered.
    func testTheListingAnswersTheAskingClient() async throws {
        let body = try! JSONSerialization.data(withJSONObject: ["connectors": [
            ["id": "a", "name": "Apple", "provider": "apple", "icon": "apple", "native": true],
            ["id": "g", "name": "Google", "provider": "google", "icon": "google", "native": false],
        ]])
        let transport = ScriptedTransport([
            HTTPResponse(status: 200, headers: ["Content-Type": "application/json"], body: body),
        ])
        let client = try makeClient(transport: transport)

        let connectors = try await client.socialConnectors(clientID: "gcid_app")

        XCTAssertEqual(connectors.map(\.provider), ["apple", "google"])
        XCTAssertEqual(connectors.map(\.native), [true, false])
        let request = try XCTUnwrap(transport.requests.first)
        let query = URLComponents(url: request.url, resolvingAgainstBaseURL: false)?.queryItems
        XCTAssertEqual(query, [URLQueryItem(name: "client_id", value: "gcid_app")])
        XCTAssertEqual(request.headers["X-Tenant-ID"], client.config.tenantID)
    }

    // A listing with no client named sends no field, and an older service
    // sends none either: nothing is claimed, which is no button.
    func testAListingWithoutTheFieldClaimsNothing() async throws {
        let client = try makeClient(transport: ScriptedTransport([
            connectorsJSON([["id": "apple", "name": "Apple", "provider": "apple"]]),
        ]))

        let connectors = try await client.socialConnectors()

        XCTAssertNil(connectors.first?.native)
        XCTAssertFalse(connectors.first?.native == true)
    }

    func testABareArrayOfConnectorsIsReadToo() throws {
        let bare = HTTPResponse(status: 200, headers: ["Content-Type": "application/json"],
                                body: try! JSONSerialization.data(withJSONObject: [["id": "apple", "name": "Apple", "provider": "apple"]]))
        XCTAssertEqual(try GGIDClient.parseSocialConnectors(bare).map(\.provider), ["apple"])
    }

    // Neither shape: an error, not an empty list that hides it.
    func testAListThatIsNeitherShapeIsInvalidResponse() {
        let other = HTTPResponse(status: 200, headers: ["Content-Type": "application/json"],
                                 body: try! JSONSerialization.data(withJSONObject: ["items": []]))
        XCTAssertThrowsError(try GGIDClient.parseSocialConnectors(other)) { error in
            XCTAssertEqual(error as? GGIDError, .invalidResponse)
        }
    }

    func testConnectorFamiliesAreNormalized() {
        XCTAssertEqual(GGIDSocialProvider(provider: "apple-vc"), .apple)
        XCTAssertEqual(GGIDSocialProvider(provider: "Google"), .google)
        XCTAssertEqual(GGIDSocialProvider(provider: "microsoft_entra"), .microsoft)
        XCTAssertEqual(GGIDSocialProvider(provider: "okta"), .enterprise)
        XCTAssertEqual(GGIDSocialConnector(id: "x", name: "", provider: "github").displayName, "GitHub")
        XCTAssertEqual(GGIDSocialConnector(id: "x", name: "Acme Okta", provider: "okta").displayName, "Acme Okta")
    }

    func testConnectorEndpointFailuresMapToErrors() async throws {
        await assertThrows(
            { _ = try await self.client(response: apiError(503, code: "unavailable", message: "down")).socialConnectors() },
            { $0 == .serverError(status: 503, requestID: nil) }
        )
        await assertThrows(
            { _ = try await self.client(response: json([:])).socialConnectors() },
            { $0 == .invalidResponse }
        )
        await assertThrows(
            { _ = try await self.client(response: apiError(429, code: "rate_limited", message: "slow down")).socialConnectors() },
            { if case .rateLimited = $0 { true } else { false } }
        )
    }

    private func client(response: HTTPResponse) throws -> GGIDClient {
        try makeClient(transport: ScriptedTransport([response]))
    }
}

final class SocialSignInTests: XCTestCase {
    func testRedirectURIIsValidatedAndItsSchemeDerived() throws {
        for bad in ["", "   ", "no-scheme", "app://cb#frag", "app://cb with space"] {
            var config = makeConfig()
            config.socialRedirectURI = bad.isEmpty ? nil : bad
            let problems = config.validate()
            if bad.isEmpty {
                XCTAssertTrue(problems.isEmpty, "nil is valid: social sign-in is simply off")
            } else {
                XCTAssertTrue(problems.contains { $0.contains("socialRedirectURI") }, "expected a problem for \(bad.debugDescription), got \(problems)")
            }
        }
        var config = makeConfig()
        config.socialRedirectURI = " virtualcourt://oauth/callback "
        XCTAssertEqual(config.socialRedirectScheme, "virtualcourt")
        XCTAssertEqual(GGIDConfig.production(clientID: "c", tenantID: "t", flow: .passwordGrant).socialRedirectURI, nil)
    }

    func testSocialSignInURLCarriesProviderRedirectAndTenant() throws {
        let client = try makeClient(transport: ScriptedTransport([]), config: socialConfig())
        let url = try client.socialSignInURL(for: GGIDSocialConnector(id: "a", name: "Apple", provider: "apple"))

        XCTAssertEqual(url.path, "/api/v1/auth/social/apple")
        let items = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
        let query = Dictionary(items.map { ($0.name, $0.value ?? "") }, uniquingKeysWith: { _, last in last })
        XCTAssertEqual(query["redirect_uri"], "virtualcourt://oauth/callback")
        XCTAssertEqual(query["tenant_id"], client.config.tenantID)
    }

    func testSocialSignInNeedsARedirectURI() async throws {
        let client = try makeClient(transport: ScriptedTransport([]), config: makeConfig())
        let connector = GGIDSocialConnector(id: "g", name: "Google", provider: "google")
        await assertThrows(
            { _ = try client.socialSignInURL(for: connector) },
            { $0 == .socialSignInUnavailable }
        )
        await assertThrows(
            { _ = try await client.signIn(with: connector, session: ScriptedWebSession(callback: demoCallback)) },
            { $0 == .socialSignInUnavailable }
        )
    }

    func testSignInStillAcceptsAFragmentTokenFromAnOlderService() async throws {
        let store = InMemorySessionStore()
        let transport = ScriptedTransport([])
        let client = try makeClient(transport: transport, config: socialConfig(), store: store)
        let session = ScriptedWebSession(callback: demoCallback)
        let connector = GGIDSocialConnector(id: "g", name: "Google", provider: "google")

        let signedIn = try await client.signIn(with: connector, session: session)

        XCTAssertEqual(signedIn.accessToken, "TOKEN")
        XCTAssertEqual(signedIn.signInProvider, "google")
        XCTAssertNil(signedIn.refreshToken, "a fragment callback carries no refresh token")
        XCTAssertEqual(client.currentSession(), signedIn, "the session is persisted")
        let opened = try XCTUnwrap(session.opened.first)
        XCTAssertEqual(opened.url.path, "/api/v1/auth/social/google")
        XCTAssertEqual(opened.scheme, "virtualcourt")
        XCTAssertTrue(transport.requests.isEmpty, "the legacy callback has no code to exchange")
    }

    func testCallbackTokenExpiryComesFromTheJWT() async throws {
        let client = try makeClient(transport: ScriptedTransport([]), config: socialConfig())
        let exp = Date(timeIntervalSince1970: 1_900_000_000)
        let token = fakeJWT(payload: ["sub": "u-1", "exp": Int(exp.timeIntervalSince1970)])
        let callback = URL(string: "virtualcourt://oauth/callback#access_token=\(token)&provider=apple")!

        let session = try client.session(fromSocialCallback: callback)

        XCTAssertEqual(session.expiresAt, exp)
        XCTAssertEqual(session.signInProvider, "apple")
        XCTAssertEqual(session.clientID, client.config.clientID)
        XCTAssertEqual(session.tenantID, client.config.tenantID)
    }

    func testProviderErrorsAndMalformedCallbacksAreReported() async throws {
        let client = try makeClient(transport: ScriptedTransport([]), config: socialConfig())
        let denied = URL(string: "virtualcourt://oauth/callback#error=access_denied&error_description=User%20declined")!
        await assertThrows(
            { _ = try client.session(fromSocialCallback: denied) },
            { $0 == .socialSignInFailed(code: "access_denied", description: "User declined") }
        )
        let empty = URL(string: "virtualcourt://oauth/callback")!
        await assertThrows(
            { _ = try client.session(fromSocialCallback: empty) },
            { $0 == .invalidResponse }
        )
        let noToken = URL(string: "virtualcourt://oauth/callback#token_type=Bearer")!
        await assertThrows(
            { _ = try client.session(fromSocialCallback: noToken) },
            { $0 == .invalidResponse }
        )
    }

    func testBrowserSheetErrorsPropagateWithoutStoringAnything() async throws {
        let store = InMemorySessionStore()
        let client = try makeClient(transport: ScriptedTransport([]), config: socialConfig(), store: store)
        let connector = GGIDSocialConnector(id: "a", name: "Apple", provider: "apple")

        await assertThrows(
            { _ = try await client.signIn(with: connector, session: ScriptedWebSession(failing: GGIDError.socialSignInCancelled)) },
            { $0 == .socialSignInCancelled }
        )
        XCTAssertNil(store.loadSession())
    }

    func testProfileOfASocialSessionFallsBackToTheAuthService() async throws {
        let token = fakeJWT(payload: ["sub": "u-1", "exp": Int(Date().addingTimeInterval(3600).timeIntervalSince1970)])
        let session = Session(
            accessToken: token, refreshToken: nil, idToken: nil,
            expiresAt: Date().addingTimeInterval(3600), scope: nil,
            clientID: "gcid_test", tenantID: "11111111-1111-1111-1111-111111111111", signInProvider: "google"
        )
        let transport = ScriptedTransport([
            json(["error": ["code": "invalid_token", "message": "audience mismatch"]], status: 401),
            json(["user_id": "u-1", "username": "ada", "email": "ada@example.test", "tenant_id": "11111111-1111-1111-1111-111111111111", "roles": []]),
        ])
        let client = try makeClient(transport: transport, store: InMemorySessionStore(initialSession: session))

        let profile = try await client.userProfile()

        XCTAssertEqual(profile.subject, "u-1")
        XCTAssertEqual(profile.name, "ada")
        XCTAssertEqual(profile.preferredUsername, "ada")
        XCTAssertEqual(profile.email, "ada@example.test")
        XCTAssertEqual(transport.requests.map(\.url.path), ["/api/v1/oauth/userinfo", "/api/v1/auth/me"])
        XCTAssertNotNil(client.currentSession(), "the social session survives the userinfo 401")
    }

    func testOAuthSessionIsClearedWhenUserinfoRejectsIt() async throws {
        let transport = ScriptedTransport([
            json(["error": ["code": "invalid_token", "message": "expired"]], status: 401),
        ])
        let client = try makeClient(transport: transport, store: InMemorySessionStore(initialSession: makeSession(expiresIn: 3600, refresh: nil)))

        await assertThrows({ _ = try await client.userProfile() }, { $0 == .sessionExpired })
        XCTAssertNil(client.currentSession())
    }

    func testPersistedSessionsWithoutTheNewFieldStillDecode() throws {
        let legacy = Data("""
        {"accessToken":"a","refreshToken":null,"idToken":null,"expiresAt":793488000,"scope":null,"clientID":"c","tenantID":"t"}
        """.utf8)
        let session = try JSONDecoder().decode(Session.self, from: legacy)
        XCTAssertNil(session.signInProvider)
    }
}

// Social sign-in as an authorization-code + PKCE flow: the request carries
// the authorize parameters, the callback's code is exchanged with the PKCE
// verifier and the session has a refresh token.
final class SocialAuthorizationCodeSignInTests: XCTestCase {
    private let connector = GGIDSocialConnector(id: "g", name: "Google", provider: "google")

    private static func query(_ url: URL) -> [String: String] {
        let items = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
        return Dictionary(items.map { ($0.name, $0.value ?? "") }, uniquingKeysWith: { _, last in last })
    }

    func testRequestCarriesTheAuthorizeParameters() throws {
        let client = try makeClient(transport: ScriptedTransport([]), config: socialConfig())

        let request = try client.socialSignInRequest(for: connector)

        XCTAssertEqual(request.url.path, "/api/v1/auth/social/google")
        XCTAssertEqual(request.callbackURLScheme, "virtualcourt")
        let query = Self.query(request.url)
        XCTAssertEqual(query["redirect_uri"], "virtualcourt://oauth/callback")
        XCTAssertEqual(query["tenant_id"], client.config.tenantID)
        XCTAssertEqual(query["client_id"], client.config.clientID)
        XCTAssertEqual(query["code_challenge"], PKCE.challenge(for: request.verifier))
        XCTAssertEqual(query["code_challenge_method"], "S256")
        XCTAssertEqual(query["scope"], client.config.scopeString)
        XCTAssertEqual(query["state"], request.state)
        XCTAssertEqual(query["nonce"], request.nonce)

        let again = try client.socialSignInRequest(for: connector)
        XCTAssertNotEqual(again.state, request.state, "every attempt gets its own state")
        XCTAssertNotEqual(again.verifier, request.verifier, "every attempt gets its own verifier")
    }

    func testSignInExchangesTheCodeAndStoresASessionWithARefreshToken() async throws {
        let store = InMemorySessionStore()
        let transport = ScriptedTransport([tokenResponse(access: "ACCESS", refresh: "REFRESH")])
        let client = try makeClient(transport: transport, config: socialConfig(), store: store)
        let session = ScriptedWebSession(callbackFor: { opened, scheme in
            let state = Self.query(opened)["state"] ?? ""
            return URL(string: "\(scheme)://oauth/callback?code=CODE&state=\(state)")!
        })

        let signedIn = try await client.signIn(with: connector, session: session)

        XCTAssertEqual(signedIn.accessToken, "ACCESS")
        XCTAssertEqual(signedIn.refreshToken, "REFRESH")
        XCTAssertEqual(signedIn.signInProvider, "google")
        XCTAssertEqual(signedIn.clientID, client.config.clientID)
        XCTAssertEqual(client.currentSession(), signedIn, "the session is persisted")

        let opened = try XCTUnwrap(session.opened.first)
        XCTAssertEqual(opened.url.path, "/api/v1/auth/social/google")
        XCTAssertEqual(opened.scheme, "virtualcourt")
        let token = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(token.method, "POST")
        XCTAssertTrue(token.url.path.hasSuffix("/oauth/token"), String(describing: token.url))
        let form = formBody(token)
        XCTAssertEqual(form["grant_type"], "authorization_code")
        XCTAssertEqual(form["code"], "CODE")
        XCTAssertEqual(form["redirect_uri"], "virtualcourt://oauth/callback")
        XCTAssertEqual(form["client_id"], client.config.clientID)
        let verifier = try XCTUnwrap(form["code_verifier"])
        XCTAssertEqual(PKCE.challenge(for: verifier), Self.query(opened.url)["code_challenge"], "the verifier must match the challenge that started the flow")
    }

    func testCallbackWithAnotherStateIsRejected() async throws {
        let store = InMemorySessionStore()
        let client = try makeClient(transport: ScriptedTransport([]), config: socialConfig(), store: store)
        let request = try client.socialSignInRequest(for: connector)
        let callback = URL(string: "virtualcourt://oauth/callback?code=CODE&state=another-session's-state")!

        await assertThrows(
            { _ = try await client.completeSocialSignIn(callback, request: request) },
            { $0 == .invalidState }
        )
        XCTAssertNil(store.loadSession(), "a callback that is not the answer to this request stores nothing")
    }

    func testProviderErrorsAndCodelessCallbacksAreReported() async throws {
        let client = try makeClient(transport: ScriptedTransport([]), config: socialConfig())
        let request = try client.socialSignInRequest(for: connector)

        let denied = URL(string: "virtualcourt://oauth/callback?error=access_denied&error_description=User%20declined&state=\(request.state)")!
        await assertThrows(
            { _ = try await client.completeSocialSignIn(denied, request: request) },
            { $0 == .socialSignInFailed(code: "access_denied", description: "User declined") }
        )
        let codeless = URL(string: "virtualcourt://oauth/callback?state=\(request.state)")!
        await assertThrows(
            { _ = try await client.completeSocialSignIn(codeless, request: request) },
            { $0 == .invalidResponse }
        )
        let empty = URL(string: "virtualcourt://oauth/callback")!
        await assertThrows(
            { _ = try await client.completeSocialSignIn(empty, request: request) },
            { $0 == .invalidResponse }
        )
    }

    func testACallbackWithAMismatchedNonceIsRejected() async throws {
        let idToken = fakeJWT(payload: ["sub": "u-1", "nonce": "some-other-nonce"])
        let store = InMemorySessionStore()
        let client = try makeClient(transport: ScriptedTransport([tokenResponse(idToken: idToken)]), config: socialConfig(), store: store)
        let session = ScriptedWebSession(callbackFor: { opened, scheme in
            let state = Self.query(opened)["state"] ?? ""
            return URL(string: "\(scheme)://oauth/callback?code=CODE&state=\(state)")!
        })

        await assertThrows(
            { _ = try await client.signIn(with: connector, session: session) },
            { $0 == .invalidState }
        )
        XCTAssertNil(store.loadSession())
    }
}
