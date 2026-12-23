import Foundation
import XCTest
@testable import GGIDClient

// Sign in with Apple from the platform's sheet: the code goes to the native
// endpoint, and the answer continues like every authorization-code sign-in
// (authorize redirect, code, PKCE exchange).

/// Stands in for the system "Sign in with Apple" sheet: answers with one
/// credential (or an error) and counts how often it was shown.
final class ScriptedNativeSession: GGIDNativeAuthorizationSession, @unchecked Sendable {
    private let lock = NSLock()
    private let answer: Result<GGIDAppleSignInCredential, any Error>
    private(set) var started = 0

    init(_ credential: GGIDAppleSignInCredential) {
        answer = .success(credential)
    }

    init(failing error: any Error) {
        answer = .failure(error)
    }

    @MainActor
    func start(presentationAnchor: GGIDPresentationAnchor?) async throws -> GGIDAppleSignInCredential {
        lock.withLock { started += 1 }
        return try answer.get()
    }
}

private let appleRedirectURI = "gg.ai.mingli:/oauth/callback"

private func appleConfig(mode: GGIDAppleSignInMode = .nativeWithWebFallback, redirectURI: String? = appleRedirectURI) -> GGIDConfig {
    var config = makeConfig()
    config.socialRedirectURI = redirectURI
    config.appleSignInMode = mode
    return config
}

private func appleClient(
    transport: HTTPTransport,
    config: GGIDConfig = appleConfig(),
    store: SessionStoring = InMemorySessionStore(),
    native: ScriptedNativeSession = ScriptedNativeSession(GGIDAppleSignInCredential(authorizationCode: "CODE-FROM-APPLE")),
    web: ScriptedWebSession = ScriptedWebSession(failing: GGIDError.socialSignInUnavailable)
) throws -> GGIDClient {
    try GGIDClient(
        config: config,
        sessionStore: store,
        transport: transport,
        nativeAuthorizationSession: native,
        webAuthenticationSession: web
    )
}

/// The service's answer to the native endpoint for an account it knows.
private func authorizeRedirect(state: String) -> HTTPResponse {
    json(["redirect": "/oauth/authorize?response_type=code&client_id=gcid_test&auth_ticket=TICKET&state=\(state)"])
}

/// Answers the three requests of a native sign-in for a known account: the
/// native endpoint (echoing the attempt's `state`, as the service does), the
/// authorize redirect it points at, and the token exchange.
private func knownAccountTransport() -> ScriptedTransport {
    ScriptedTransport(responder: { request in
        let path = request.url.path
        if path.hasSuffix("/auth/social/apple/native") {
            return authorizeRedirect(state: jsonBody(request)["state"] as? String ?? "")
        }
        if path.hasSuffix("/oauth/authorize") {
            let state = query(request)["state"] ?? ""
            return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=\(state)"])
        }
        if path.hasSuffix("/oauth/token") {
            return tokenResponse(access: "ACCESS", refresh: "REFRESH")
        }
        return json(["error": "unexpected request \(path)", "error_code": "unexpected"], status: 500)
    })
}

/// A browser sheet that answers the Apple page with a callback carrying the
/// `state` of the request that opened it.
private func appleWebSession() -> ScriptedWebSession {
    ScriptedWebSession(callbackFor: { opened, scheme in
        let items = URLComponents(url: opened, resolvingAgainstBaseURL: false)?.queryItems ?? []
        let state = items.first { $0.name == "state" }?.value ?? ""
        return URL(string: "\(scheme)://oauth/callback?code=CODE&state=\(state)")!
    })
}

final class AppleNativeSignInTests: XCTestCase {
    func testAKnownAccountSignsInWithACodeAndARefreshToken() async throws {
        let store = InMemorySessionStore()
        let transport = knownAccountTransport()
        let native = ScriptedNativeSession(GGIDAppleSignInCredential(authorizationCode: "CODE-FROM-APPLE", givenName: "Ada", familyName: "Lovelace"))
        let client = try appleClient(transport: transport, store: store, native: native)

        let outcome = try await client.signInWithApple()

        guard case .signedIn(let session) = outcome else {
            return XCTFail("expected a signed-in session, got \(outcome)")
        }
        XCTAssertEqual(session.accessToken, "ACCESS")
        XCTAssertEqual(session.refreshToken, "REFRESH", "the session is made the way every code sign-in is")
        XCTAssertEqual(session.signInProvider, "apple")
        XCTAssertEqual(client.currentSession(), session, "the session is persisted")
        XCTAssertEqual(native.started, 1, "the sheet is shown once")
        XCTAssertEqual(transport.requests.map(\.url.path), [
            "/api/v1/auth/social/apple/native", "/oauth/authorize", "/oauth/token",
        ])
    }

    func testTheSheetCodeGoesToTheNativeEndpointWithTheAuthorizeParameters() async throws {
        let transport = knownAccountTransport()
        let client = try appleClient(
            transport: transport,
            native: ScriptedNativeSession(GGIDAppleSignInCredential(authorizationCode: "CODE-FROM-APPLE", givenName: "Ada", familyName: "Lovelace"))
        )

        _ = try await client.signInWithApple()

        let native = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(native.method, "POST")
        XCTAssertNil(native.headers["Authorization"], "the endpoint is reached before there is a session")
        let body = jsonBody(native)
        XCTAssertEqual(body["code"] as? String, "CODE-FROM-APPLE")
        XCTAssertEqual(body["client_id"] as? String, client.config.clientID)
        XCTAssertEqual(body["redirect_uri"] as? String, appleRedirectURI)
        XCTAssertEqual(body["code_challenge_method"] as? String, "S256")
        XCTAssertEqual(body["scope"] as? String, client.config.scopeString)
        XCTAssertEqual((body["user"] as? [String: Any]).map { $0.keys.sorted() }, ["first_name", "last_name"],
                     "the sheet's answer contributes the name; an address is never taken from it")
        XCTAssertNotNil(body["state"])
        XCTAssertNotNil(body["nonce"])

        // The continuation is the one of every code sign-in: the authorize
        // redirect is not followed, and the code is exchanged with the
        // verifier that matches the challenge the endpoint was given.
        let authorize = try XCTUnwrap(transport.requests.dropFirst().first)
        XCTAssertEqual(authorize.method, "GET")
        XCTAssertFalse(authorize.followRedirects, "the redirect carries the code; following it would leave for the app's scheme")
        XCTAssertEqual(query(authorize)["auth_ticket"], "TICKET")
        XCTAssertEqual(query(authorize)["state"], body["state"] as? String)
        let token = try XCTUnwrap(transport.requests.dropFirst(2).first)
        let form = formBody(token)
        XCTAssertEqual(form["grant_type"], "authorization_code")
        XCTAssertEqual(form["code"], "CODE")
        XCTAssertEqual(form["redirect_uri"], appleRedirectURI)
        let verifier = try XCTUnwrap(form["code_verifier"])
        XCTAssertEqual(PKCE.challenge(for: verifier), body["code_challenge"] as? String)
    }

    func testANameTheSheetDidNotReturnIsNotSent() async throws {
        let transport = knownAccountTransport()
        let client = try appleClient(transport: transport)

        _ = try await client.signInWithApple()

        // The name comes with the first authorization only.
        XCTAssertNil(jsonBody(try XCTUnwrap(transport.requests.first))["user"])
    }

    func testAFirstSignInAsksForTheChoiceAndCreateFinishesIt() async throws {
        // The choice has a state of its own; the authorize redirect that
        // finishes the sign-in carries the attempt's, as the service does.
        var attemptState = ""
        let transport = ScriptedTransport(responder: { request in
            if request.url.path.hasSuffix("/auth/social/apple/native") {
                attemptState = jsonBody(request)["state"] as? String ?? ""
                return json(["account_choice": [
                    "state": "CHOICE-STATE", "provider": "apple", "email": "ada@privaterelay.appleid.com",
                    "name": "Ada Lovelace", "expires_in": 300,
                ]])
            }
            if request.url.path.hasSuffix("/auth/social/provision") {
                return authorizeRedirect(state: attemptState)
            }
            if request.url.path.hasSuffix("/oauth/authorize") {
                return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=\(query(request)["state"] ?? "")"])
            }
            if request.url.path.hasSuffix("/oauth/token") {
                return tokenResponse(access: "ACCESS", refresh: "REFRESH")
            }
            return json(["error": "unexpected request", "error_code": "unexpected"], status: 500)
        })
        let store = InMemorySessionStore()
        let client = try appleClient(transport: transport, store: store)

        let outcome = try await client.signInWithApple()

        guard case .accountChoiceRequired(let choice) = outcome else {
            return XCTFail("expected the account choice, got \(outcome)")
        }
        XCTAssertEqual(choice.email, "ada@privaterelay.appleid.com")
        XCTAssertEqual(choice.name, "Ada Lovelace")
        XCTAssertEqual(choice.expiresIn, 300)
        XCTAssertNil(store.loadSession(), "nothing is signed in until the person chose")

        let finished = try await client.resolveAccountChoice(choice, action: .create)

        guard case .signedIn(let session) = finished else {
            return XCTFail("expected a signed-in session, got \(finished)")
        }
        XCTAssertEqual(session.accessToken, "ACCESS")
        XCTAssertEqual(client.currentSession(), session)
        let provision = try XCTUnwrap(transport.requests.first { $0.url.path.hasSuffix("/auth/social/provision") })
        XCTAssertEqual(provision.method, "POST")
        let body = jsonBody(provision)
        XCTAssertEqual(body["state"] as? String, "CHOICE-STATE")
        XCTAssertEqual(body["action"] as? String, "create")
        XCTAssertNil(body["username"], "create sends no credentials")
        XCTAssertEqual(transport.requests.map(\.url.path), [
            "/api/v1/auth/social/apple/native", "/api/v1/auth/social/provision", "/oauth/authorize", "/oauth/token",
        ])
    }

    func testBindingToAnAccountWithASecondFactorTakesTwoSteps() async throws {
        let config = appleConfig()
        let attempt = AppleSignInAttempt(config: config)
        let transport = ScriptedTransport(responder: { request in
            if request.url.path.hasSuffix("/oauth/authorize") {
                return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=\(query(request)["state"] ?? "")"])
            }
            if request.url.path.hasSuffix("/oauth/token") {
                return tokenResponse(access: "ACCESS", refresh: "REFRESH")
            }
            let body = jsonBody(request)
            if body["mfa_code"] == nil {
                return json(["error": "MFA required", "error_code": "mfa_required", "mfa_required": true], status: 403)
            }
            return authorizeRedirect(state: attempt.state)
        })
        let client = try appleClient(transport: transport, config: config)
        let choice = GGIDAccountChoice(email: nil, name: nil, expiresIn: 300, state: "CHOICE-STATE", attempt: attempt)

        let first = try await client.resolveAccountChoice(choice, action: .bind(username: "ada", password: "hunter2", mfaCode: nil))

        guard case .mfaRequired = first else {
            return XCTFail("expected the second factor to be asked for, got \(first)")
        }
        XCTAssertNil(client.currentSession())

        let second = try await client.resolveAccountChoice(choice, action: .bind(username: "ada", password: "hunter2", mfaCode: "123456"))

        guard case .signedIn(let session) = second else {
            return XCTFail("expected a signed-in session, got \(second)")
        }
        XCTAssertEqual(session.accessToken, "ACCESS")
        let requests = transport.requests.filter { $0.url.path.hasSuffix("/auth/social/provision") }
        XCTAssertEqual(requests.count, 2)
        let firstBody = jsonBody(try XCTUnwrap(requests.first))
        XCTAssertEqual(firstBody["action"] as? String, "bind")
        XCTAssertEqual(firstBody["username"] as? String, "ada")
        XCTAssertEqual(firstBody["password"] as? String, "hunter2")
        XCTAssertNil(firstBody["mfa_code"])
        XCTAssertEqual(jsonBody(try XCTUnwrap(requests.last))["mfa_code"] as? String, "123456")
    }

    func testChoiceFailuresAreTheSignInFailures() async throws {
        let locked = HTTPResponse(
            status: 423,
            headers: ["Content-Type": "application/json", "Retry-After": "30"],
            body: try! JSONSerialization.data(withJSONObject: ["error": "account locked", "error_code": "account_locked"])
        )
        let cases: [(response: HTTPResponse, error: GGIDError)] = [
            (json(["error": "invalid credentials", "error_code": "invalid_credentials"], status: 401), .invalidCredentials(remainingAttempts: nil)),
            (json(["error": "invalid MFA code", "error_code": "invalid_mfa"], status: 401), .invalidMFACode),
            (locked, .accountLocked(retryAfter: 30)),
            (json(["error": "too many login attempts", "error_code": "rate_limited"], status: 429), .rateLimited(retryAfter: nil)),
            (json(["error": "an account with this email already exists", "error_code": "email_taken"], status: 409), .emailTaken),
            (json(["error": "linked to another account", "error_code": "already_linked"], status: 409), .socialSignInFailed(code: "already_linked", description: nil)),
            (json(["error": "this account has no password", "error_code": "password_not_set"], status: 400), .socialSignInFailed(code: "password_not_set", description: nil)),
            (json(["error": "invalid or expired state", "error_code": "invalid_state"], status: 400), .invalidState),
        ]
        for (response, expected) in cases {
            let client = try appleClient(transport: ScriptedTransport([response]))
            await assertThrows(
                { _ = try await client.resolveAccountChoice(self.pendingChoice(config: client.config), action: .create) },
                { $0 == expected }
            )
            XCTAssertNil(client.currentSession())
        }
    }

    // MARK: - adopting the anonymous account

    func testAdoptingTheAnonymousAccountSendsItsBearerAndFinishesLikeCreate() async throws {
        // The choice has a state of its own; the authorize redirect that
        // finishes the sign-in carries the attempt's, as the service does.
        var attemptState = ""
        let transport = ScriptedTransport(responder: { request in
            if request.url.path.hasSuffix("/auth/social/apple/native") {
                attemptState = jsonBody(request)["state"] as? String ?? ""
                return json(["account_choice": [
                    "state": "CHOICE-STATE", "provider": "apple", "email": "ada@privaterelay.appleid.com",
                    "name": "Ada Lovelace", "expires_in": 300,
                ]])
            }
            if request.url.path.hasSuffix("/auth/social/provision") {
                return authorizeRedirect(state: attemptState)
            }
            if request.url.path.hasSuffix("/oauth/authorize") {
                return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=\(query(request)["state"] ?? "")"])
            }
            if request.url.path.hasSuffix("/oauth/token") {
                return tokenResponse(access: "ACCESS", refresh: "REFRESH")
            }
            return json(["error": "unexpected request", "error_code": "unexpected"], status: 500)
        })
        let store = InMemorySessionStore()
        let client = try appleClient(transport: transport, store: store)

        guard case .accountChoiceRequired(let choice) = try await client.signInWithApple() else {
            return XCTFail("expected the account choice")
        }

        let finished = try await client.resolveAccountChoice(choice, action: .adoptAnonymous(bearer: "ANON-ACCESS"))

        guard case .signedIn(let session) = finished else {
            return XCTFail("expected a signed-in session, got \(finished)")
        }
        XCTAssertEqual(session.accessToken, "ACCESS", "the session's tokens come from the token endpoint, as for create")
        XCTAssertEqual(session.refreshToken, "REFRESH")
        XCTAssertEqual(session.signInProvider, "apple")
        XCTAssertEqual(client.currentSession(), session)

        let provision = try XCTUnwrap(transport.requests.first { $0.url.path.hasSuffix("/auth/social/provision") })
        XCTAssertEqual(provision.method, "POST")
        XCTAssertEqual(provision.headers["Authorization"], "Bearer ANON-ACCESS",
                       "the anonymous user's access token is the proof, in the Authorization header")
        let body = jsonBody(provision)
        XCTAssertEqual(body.keys.sorted(), ["action", "state"], "nothing but the state and the action: no credentials")
        XCTAssertEqual(body["action"] as? String, "adopt")
        XCTAssertEqual(body["state"] as? String, "CHOICE-STATE")
        XCTAssertNil(body["username"])
        XCTAssertNil(body["password"])
        XCTAssertNil(body["mfa_code"])

        // The continuation is create's, and the anonymous token is not
        // carried into it.
        let authorize = try XCTUnwrap(transport.requests.first { $0.url.path.hasSuffix("/oauth/authorize") })
        let token = try XCTUnwrap(transport.requests.first { $0.url.path.hasSuffix("/oauth/token") })
        XCTAssertNil(authorize.headers["Authorization"])
        XCTAssertNil(token.headers["Authorization"])
        XCTAssertEqual(formBody(token)["grant_type"], "authorization_code")
        XCTAssertEqual(formBody(token)["code"], "CODE")
        XCTAssertEqual(transport.requests.map(\.url.path), [
            "/api/v1/auth/social/apple/native", "/api/v1/auth/social/provision", "/oauth/authorize", "/oauth/token",
        ])
    }

    func testAdoptingSendsTheAnonymousTokenAndNotTheStoredSession() async throws {
        // A device with someone's session stored: the provision request
        // carries the anonymous bearer, and only that.
        let stored = makeSession(expiresIn: 3600, refresh: "STORED-REFRESH")
        let store = InMemorySessionStore(initialSession: stored)
        let choice = pendingChoice()
        let transport = ScriptedTransport(responder: { request in
            let path = request.url.path
            if path.hasSuffix("/auth/social/provision") {
                return authorizeRedirect(state: choice.attempt.state)
            }
            if path.hasSuffix("/oauth/authorize") {
                return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=\(query(request)["state"] ?? "")"])
            }
            if path.hasSuffix("/oauth/token") {
                return tokenResponse(access: "ADOPTED-ACCESS", refresh: "ADOPTED-REFRESH")
            }
            return json(["error": "unexpected request", "error_code": "unexpected"], status: 500)
        })
        let client = try appleClient(transport: transport, store: store)

        _ = try await client.resolveAccountChoice(choice, action: .adoptAnonymous(bearer: "ANON-ACCESS"))

        let provision = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(provision.headers["Authorization"], "Bearer ANON-ACCESS")
        XCTAssertNotEqual(provision.headers["Authorization"], "Bearer \(stored.accessToken)")
        XCTAssertEqual(client.currentSession()?.accessToken, "ADOPTED-ACCESS", "the adopted account's session replaces the stored one")
    }

    func testABearerTheServiceRefusesIsTheCredentialRefusal() async throws {
        // The service's envelope for a refused bearer is the one for a wrong
        // password: create and adopt read it the same way.
        let refused = json(["error": "invalid credentials", "error_code": "invalid_credentials"], status: 401)
        let actions: [GGIDAccountChoiceAction] = [.adoptAnonymous(bearer: "NOT-AN-ANONYMOUS-TOKEN"), .create]
        for action in actions {
            let client = try appleClient(transport: ScriptedTransport([refused]))
            await assertThrows(
                { _ = try await client.resolveAccountChoice(self.pendingChoice(config: client.config), action: action) },
                { $0 == .invalidCredentials(remainingAttempts: nil) }
            )
            XCTAssertNil(client.currentSession())
        }

        // A gateway that refuses the token before the service sees it answers
        // 401 in its own words: for adopt still the credential refusal.
        let bare = try appleClient(transport: ScriptedTransport([json(["error": "unauthenticated"], status: 401)]))
        await assertThrows(
            { _ = try await bare.resolveAccountChoice(self.pendingChoice(config: bare.config), action: .adoptAnonymous(bearer: "NOT-AN-ANONYMOUS-TOKEN")) },
            { $0 == .invalidCredentials(remainingAttempts: nil) }
        )
        XCTAssertNil(bare.currentSession())
    }

    func testAdoptingMapsEmailTakenAndAlreadyLinkedLikeCreate() async throws {
        let cases: [(response: HTTPResponse, error: GGIDError)] = [
            (json(["error": "an account with this email already exists", "error_code": "email_taken"], status: 409), .emailTaken),
            (json(["error": "linked to another account", "error_code": "already_linked"], status: 409), .socialSignInFailed(code: "already_linked", description: nil)),
            (json(["error": "invalid or expired state", "error_code": "invalid_state"], status: 400), .invalidState),
        ]
        let actions: [GGIDAccountChoiceAction] = [.adoptAnonymous(bearer: "ANON-ACCESS"), .create]
        for (response, expected) in cases {
            for action in actions {
                let client = try appleClient(transport: ScriptedTransport([response]))
                await assertThrows(
                    { _ = try await client.resolveAccountChoice(self.pendingChoice(config: client.config), action: action) },
                    { $0 == expected }
                )
                XCTAssertNil(client.currentSession())
            }
        }
    }

    func testASheetThatCannotRunFallsBackToTheBrowserFlow() async throws {
        let transport = ScriptedTransport([tokenResponse(access: "WEB-ACCESS", refresh: "WEB-REFRESH")])
        let web = appleWebSession()
        let client = try appleClient(transport: transport, native: ScriptedNativeSession(failing: GGIDError.appleSignInUnavailable), web: web)

        let outcome = try await client.signInWithApple()

        guard case .signedIn(let session) = outcome else {
            return XCTFail("expected a signed-in session, got \(outcome)")
        }
        XCTAssertEqual(session.accessToken, "WEB-ACCESS")
        XCTAssertEqual(session.signInProvider, "apple")
        let opened = try XCTUnwrap(web.opened.first)
        XCTAssertEqual(opened.url.path, "/api/v1/auth/social/apple")
        XCTAssertEqual(opened.scheme, "gg.ai.mingli")
        XCTAssertEqual(transport.requests.map(\.url.path), ["/oauth/token"], "the browser flow exchanges its code; nothing is posted to the native endpoint")
    }

    func testAServiceWithoutTheNativeEndpointFallsBackToTheBrowserFlow() async throws {
        let transport = ScriptedTransport([
            // Each answer that means "no native sign-in here", each followed
            // by the token exchange of the browser flow that replaces it.
            HTTPResponse(status: 404, headers: ["Content-Type": "application/json"], body: Data("{\"error\":\"not found\",\"error_code\":\"not_found\"}".utf8)),
            tokenResponse(access: "WEB-ACCESS"),
            HTTPResponse(status: 302, headers: ["Location": "/api/v1/auth/social/apple?redirect_uri=x"]),
            tokenResponse(access: "WEB-ACCESS"),
            json(["error": "native sign-in is not enabled", "error_code": "native_not_enabled"], status: 403),
            tokenResponse(access: "WEB-ACCESS"),
        ])
        let client = try appleClient(transport: transport, web: appleWebSession())

        // A service built before the endpoint answers 404, or redirects the
        // POST as if it were the browser flow's start, or has no native
        // sign-in for this client: each is "not here", not a failure.
        for _ in 0..<3 {
            let outcome = try await client.signInWithApple()
            guard case .signedIn(let session) = outcome else {
                return XCTFail("expected a signed-in session, got \(outcome)")
            }
            XCTAssertEqual(session.accessToken, "WEB-ACCESS")
        }
    }

    func testAnExpiredSheetCodeIsReportedAndNeverRetried() async throws {
        let transport = ScriptedTransport([json(["error": "the authorization code was rejected", "error_code": "invalid_code"], status: 400)])
        let web = appleWebSession()
        let client = try appleClient(transport: transport, web: web)

        await assertThrows({ _ = try await client.signInWithApple() }, { $0 == .socialSignInFailed(code: "invalid_code", description: nil) })
        XCTAssertTrue(web.opened.isEmpty, "a code the service refused is not the browser flow's business")
        XCTAssertNil(client.currentSession())
    }

    func testTheModeDecidesWhetherThereIsAFallback() async throws {
        // Native only: a sheet that cannot run is reported, the browser is never opened.
        let nativeOnly = try appleClient(
            transport: ScriptedTransport([]),
            config: appleConfig(mode: .nativeOnly),
            native: ScriptedNativeSession(failing: GGIDError.appleSignInUnavailable),
            web: appleWebSession()
        )
        await assertThrows({ _ = try await nativeOnly.signInWithApple() }, { $0 == .socialSignInUnavailable })

        // Web only: the sheet is never shown.
        let webOnlyTransport = ScriptedTransport([tokenResponse(access: "WEB-ACCESS")])
        let web = appleWebSession()
        let webOnly = try appleClient(transport: webOnlyTransport, config: appleConfig(mode: .webOnly), web: web)
        _ = try await webOnly.signInWithApple()
        XCTAssertEqual(web.opened.count, 1)
        XCTAssertEqual(webOnlyTransport.requests.count, 1)
    }

    func testCancellingTheSheetIsReportedAndNeverFallsBack() async throws {
        let transport = ScriptedTransport([])
        let web = appleWebSession()
        let store = InMemorySessionStore()
        let client = try appleClient(transport: transport, store: store, native: ScriptedNativeSession(failing: GGIDError.socialSignInCancelled), web: web)

        await assertThrows({ _ = try await client.signInWithApple() }, { $0 == .socialSignInCancelled })
        XCTAssertTrue(transport.requests.isEmpty)
        XCTAssertTrue(web.opened.isEmpty)
        XCTAssertNil(store.loadSession())
    }

    func testANativeSignInNeedsTheRedirectURI() async throws {
        let transport = ScriptedTransport([])
        let client = try appleClient(transport: transport, config: appleConfig(redirectURI: nil))

        await assertThrows({ _ = try await client.signInWithApple() }, { $0 == .socialSignInUnavailable })
        XCTAssertTrue(transport.requests.isEmpty, "nothing is posted before the callback address is known")
    }

    func testATicketTheAuthorizeStepDoesNotHonourIsReported() async throws {
        let transport = ScriptedTransport(responder: { request in
            if request.url.path.hasSuffix("/oauth/authorize") {
                return html("<html>Sign in</html>") // the login page: no code
            }
            return authorizeRedirect(state: jsonBody(request)["state"] as? String ?? "")
        })
        let client = try appleClient(transport: transport)

        await assertThrows({ _ = try await client.signInWithApple() }, { $0 == .authTicketRejected })
    }

    func testAStateThatIsNotTheAttemptsIsRejected() async throws {
        let transport = ScriptedTransport(responder: { request in
            if request.url.path.hasSuffix("/oauth/authorize") {
                return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=someone-elses-state"])
            }
            return authorizeRedirect(state: jsonBody(request)["state"] as? String ?? "")
        })
        let store = InMemorySessionStore()
        let client = try appleClient(transport: transport, store: store)

        await assertThrows({ _ = try await client.signInWithApple() }, { $0 == .invalidState })
        XCTAssertNil(store.loadSession())
        XCTAssertFalse(transport.requests.contains(where: { $0.url.path.hasSuffix("/oauth/token") }), "a code that is not the answer to this attempt is never exchanged")
    }

    func testAConsentStepIsPassedToTheApp() async throws {
        var consentState = ""
        let transport = ScriptedTransport(responder: { request in
            if request.url.path.hasSuffix("/oauth/authorize") {
                consentState = query(request)["state"] ?? ""
                return json(["status": "consent_required", "consent_url": "/oauth/consent?req=1", "client_id": "gcid_test",
                             "client_name": "MingLi", "requested_scopes": ["openid", "profile", "offline_access"],
                             "state": consentState])
            }
            if request.url.path.hasSuffix("/oauth/consent") {
                return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=\(consentState)"])
            }
            if request.url.path.hasSuffix("/oauth/token") {
                return tokenResponse(access: "ACCESS", refresh: "REFRESH")
            }
            return authorizeRedirect(state: jsonBody(request)["state"] as? String ?? "")
        })
        let store = InMemorySessionStore()
        let client = try appleClient(transport: transport, store: store)

        let outcome = try await client.signInWithApple()

        guard case .consentRequired(let consent) = outcome else {
            return XCTFail("expected the consent step, got \(outcome)")
        }
        XCTAssertEqual(consent.clientName, "MingLi")
        XCTAssertNil(store.loadSession(), "nothing is signed in before the approval")

        // The approval stores the session like any other step of the sign-in,
        // and it still says where the sign-in came from.
        let session = try await client.approveConsent(consent)
        XCTAssertEqual(session.accessToken, "ACCESS")
        XCTAssertEqual(session.signInProvider, "apple")
        XCTAssertEqual(client.currentSession()?.signInProvider, "apple")
    }

    func testAConsentStepCanBeApprovedByTheSDKItself() async throws {
        var consentState = ""
        let transport = ScriptedTransport(responder: { request in
            if request.url.path.hasSuffix("/oauth/authorize") {
                consentState = query(request)["state"] ?? ""
                return json(["status": "consent_required", "consent_url": "/oauth/consent?req=1", "state": consentState])
            }
            if request.url.path.hasSuffix("/oauth/consent") {
                return HTTPResponse(status: 302, headers: ["Location": "\(appleRedirectURI)?code=CODE&state=\(consentState)"])
            }
            if request.url.path.hasSuffix("/oauth/token") {
                return tokenResponse(access: "ACCESS", refresh: "REFRESH")
            }
            return authorizeRedirect(state: jsonBody(request)["state"] as? String ?? "")
        })
        var config = appleConfig()
        config.automaticallyApproveConsent = true
        let client = try appleClient(transport: transport, config: config)

        let outcome = try await client.signInWithApple()

        guard case .signedIn(let session) = outcome else {
            return XCTFail("expected the consent to be approved by the SDK, got \(outcome)")
        }
        XCTAssertEqual(session.accessToken, "ACCESS")
        XCTAssertEqual(session.signInProvider, "apple")
    }

    // MARK: - fixtures

    /// A choice as the native endpoint hands it out, for calling
    /// `resolveAccountChoice` without signing in first.
    private func pendingChoice(config: GGIDConfig = appleConfig()) -> GGIDAccountChoice {
        GGIDAccountChoice(email: "ada@privaterelay.appleid.com", name: nil, expiresIn: 300, state: "CHOICE-STATE", attempt: AppleSignInAttempt(config: config))
    }
}
