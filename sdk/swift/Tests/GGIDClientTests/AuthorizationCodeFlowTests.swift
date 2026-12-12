import Foundation
import XCTest
@testable import GGIDClient

/// Browser-less hosted login: verify -> auth_ticket -> authorize (302 not
/// followed) -> PKCE code exchange.
final class AuthorizationCodeFlowTests: XCTestCase {
    private static let tenantID = "11111111-1111-1111-1111-111111111111"

    /// Answers like the real deployment does; the authorize step echoes `state`.
    private func hostedLoginResponder(
        verify: @escaping (HTTPRequest) -> HTTPResponse = { _ in
            json(["user_id": "user-1", "tenant_id": tenantID, "username": "ada", "mfa_required": false, "auth_ticket": "ticket-1"])
        },
        authorize: @escaping (HTTPRequest) -> HTTPResponse = { request in
            let state = query(request)["state"] ?? ""
            return HTTPResponse(status: 302, headers: ["Location": "com.example.app:/callback?code=code-1&state=\(state)"])
        },
        token: @escaping (HTTPRequest) -> HTTPResponse = { _ in tokenResponse() }
    ) -> ScriptedTransport {
        ScriptedTransport { request in
            switch (request.method, request.url.path) {
            case ("POST", "/api/v1/auth/verify"): verify(request)
            case ("GET", "/oauth/authorize"): authorize(request)
            case ("POST", "/oauth/token"): token(request)
            default: HTTPResponse(status: 599, headers: ["X-Unexpected-Path": request.url.path])
            }
        }
    }

    func testHappyPathSendsVerifyAuthorizeWithoutRedirectThenExchangesCode() async throws {
        let store = InMemorySessionStore()
        let transport = hostedLoginResponder()
        let client = try makeClient(transport: transport, store: store)

        let result = try await client.signIn(username: "ada", password: "p@ss w0rd&x")

        let session = try XCTUnwrap(signedIn(result))
        XCTAssertEqual(session.accessToken, "access-1")
        XCTAssertEqual(session.refreshToken, "refresh-1")
        XCTAssertEqual(session.idToken, "id-token-1")
        XCTAssertEqual(session.clientID, "gcid_test")
        XCTAssertEqual(session.tenantID, Self.tenantID)
        XCTAssertEqual(session.expiresAt.timeIntervalSinceNow, 900, accuracy: 5)
        XCTAssertEqual(store.loadSession(), session)
        XCTAssertEqual(transport.requests.count, 3)

        // 1. verify: JSON body with the credentials and the tenant, no bearer token.
        let verify = transport.requests[0]
        XCTAssertEqual(verify.method, "POST")
        XCTAssertEqual(verify.url.absoluteString, "https://auth.example.test/api/v1/auth/verify")
        XCTAssertEqual(verify.headers["Content-Type"], "application/json")
        XCTAssertEqual(verify.headers["X-Tenant-ID"], Self.tenantID)
        XCTAssertNil(verify.headers["Authorization"])
        let verifyBody = jsonBody(verify)
        XCTAssertEqual(verifyBody["username"] as? String, "ada")
        XCTAssertEqual(verifyBody["password"] as? String, "p@ss w0rd&x")
        XCTAssertEqual(verifyBody["tenant_id"] as? String, Self.tenantID)
        XCTAssertNil(verifyBody["mfa_code"])

        // 2. authorize: the ticket travels in the query, the 302 is NOT followed.
        let authorize = transport.requests[1]
        XCTAssertEqual(authorize.method, "GET")
        XCTAssertTrue(authorize.url.absoluteString.hasPrefix("https://auth.example.test/oauth/authorize?"), authorize.url.absoluteString)
        XCTAssertFalse(authorize.followRedirects)
        let authorizeQuery = query(authorize)
        XCTAssertEqual(authorizeQuery["response_type"], "code")
        XCTAssertEqual(authorizeQuery["client_id"], "gcid_test")
        XCTAssertEqual(authorizeQuery["redirect_uri"], "com.example.app:/callback")
        XCTAssertEqual(authorizeQuery["scope"], "openid profile offline_access")
        XCTAssertEqual(authorizeQuery["auth_ticket"], "ticket-1")
        XCTAssertEqual(authorizeQuery["code_challenge_method"], "S256")
        XCTAssertEqual(authorizeQuery["state"]?.count, 32)
        XCTAssertEqual(authorizeQuery["nonce"]?.count, 32)

        // 3. token: PKCE verifier matches the challenge sent in step 2.
        let token = transport.requests[2]
        XCTAssertEqual(token.method, "POST")
        XCTAssertEqual(token.url.absoluteString, "https://auth.example.test/oauth/token")
        XCTAssertEqual(token.headers["X-Tenant-ID"], Self.tenantID)
        let form = formBody(token)
        XCTAssertEqual(form["grant_type"], "authorization_code")
        XCTAssertEqual(form["code"], "code-1")
        XCTAssertEqual(form["redirect_uri"], "com.example.app:/callback")
        XCTAssertEqual(form["client_id"], "gcid_test")
        let verifier = try XCTUnwrap(form["code_verifier"])
        XCTAssertEqual(PKCE.challenge(for: verifier), authorizeQuery["code_challenge"])
        XCTAssertGreaterThanOrEqual(verifier.count, 43)
        XCTAssertLessThanOrEqual(verifier.count, 128)
    }

    func testWrongPasswordStopsAfterVerify() async throws {
        let transport = ScriptedTransport([
            json(["error": "invalid credentials", "remaining_attempts": 3, "max_attempts": 5], status: 401),
        ])
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "wrong") }) { $0 == .invalidCredentials(remainingAttempts: 3) }
        XCTAssertEqual(transport.requests.count, 1)
        XCTAssertNil(client.currentSession())
    }

    func testLockedAccountCarriesRetryAfter() async throws {
        let transport = ScriptedTransport([
            json(["error": "account locked", "locked": true, "retry_after": 900, "recovery": "Use Forgot Password"], status: 423),
        ])
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .accountLocked(retryAfter: 900) }
    }

    func testRateLimitCarriesRetryAfter() async throws {
        let transport = ScriptedTransport([
            HTTPResponse(status: 429, headers: ["Retry-After": "60"], body: Data("{\"error\":\"too many login attempts\"}".utf8)),
        ])
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .rateLimited(retryAfter: 60) }
    }

    func testServerErrorMapsToServerError() async throws {
        let transport = ScriptedTransport([apiError(500, code: "INTERNAL", message: "internal server error", requestID: "req-7")])
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .serverError(status: 500, requestID: "req-7") }
    }

    func testVerifySuccessWithoutTicketIsTreatedAsUnavailable() async throws {
        // Redis down: the server omits auth_ticket (login page falls back to a re-render).
        let transport = ScriptedTransport([json(["user_id": "user-1", "mfa_required": false])])
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) {
            if case .serverError(let status, _) = $0 { return status == 503 }
            return false
        }
    }

    func testMFARequiredThenCodeCompletesSignIn() async throws {
        let transport = hostedLoginResponder(verify: { request in
            let body = jsonBody(request)
            if body["mfa_code"] == nil {
                return apiError(403, code: "FORBIDDEN", message: "MFA required")
            }
            return json(["user_id": "user-1", "mfa_required": false, "auth_ticket": "ticket-2"])
        })
        let client = try makeClient(transport: transport)

        let first = try await client.signIn(username: "ada", password: "right")
        guard case .mfaRequired(let challenge) = first else {
            return XCTFail("expected .mfaRequired, got \(first)")
        }
        XCTAssertEqual(challenge.username, "ada")
        XCTAssertNil(client.currentSession())
        XCTAssertEqual(transport.requests.count, 1)

        let second = try await client.verifyMFA(challenge, code: "123456")
        let session = try XCTUnwrap(signedIn(second))
        XCTAssertEqual(session.accessToken, "access-1")
        XCTAssertEqual(transport.requests.count, 4)
        XCTAssertEqual(jsonBody(transport.requests[1])["mfa_code"] as? String, "123456")
        XCTAssertEqual(jsonBody(transport.requests[1])["password"] as? String, "right")
        XCTAssertEqual(query(transport.requests[2])["auth_ticket"], "ticket-2")
    }

    func testWrongMFACodeIsInvalidMFACode() async throws {
        let transport = ScriptedTransport([apiError(401, code: "UNAUTHENTICATED", message: "invalid MFA code")])
        let client = try makeClient(transport: transport)
        let challenge = GGIDClient.MFAChallenge(username: "ada", enrollmentRequired: false, methods: ["totp"], password: "right")
        await assertThrows({ try await client.verifyMFA(challenge, code: "000000") }) { $0 == .invalidMFACode }
        XCTAssertNil(client.currentSession())
    }

    func testPasswordChangeRequiredSurfacesWithoutSession() async throws {
        let transport = ScriptedTransport([
            json(["user_id": "user-9", "must_change_password": true, "mfa_required": false]),
        ])
        let client = try makeClient(transport: transport)
        let result = try await client.signIn(username: "ada", password: "expired")
        XCTAssertEqual(result, .passwordChangeRequired(userID: "user-9"))
        XCTAssertNil(client.currentSession())
    }

    func testTicketRejectedWhenAuthorizeRendersLoginPage() async throws {
        let transport = ScriptedTransport([
            json(["auth_ticket": "stale"]),
            html("<html><form id='login'></form></html>"),
        ])
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .authTicketRejected }
        XCTAssertEqual(transport.requests.count, 2)
    }

    func testRedirectQueryIsDecodedLikeAForm() {
        // url.Values.Encode: '+' is a space, '%2B' is a literal plus, '%3A' a colon.
        let query = GGIDClient.locationQuery("com.example.app:/callback?code=a+b%2Bc%3Ad&state=s1&error_description=user+denied&empty=")
        XCTAssertEqual(query["code"], "a b+c:d")
        XCTAssertEqual(query["state"], "s1")
        XCTAssertEqual(query["error_description"], "user denied")
        XCTAssertEqual(query["empty"], "")
        XCTAssertTrue(GGIDClient.locationQuery("com.example.app:/callback").isEmpty)
    }

    func testAuthorizeErrorsMapToTypedErrors() async throws {
        let cases: [(response: HTTPResponse, expected: GGIDError)] = [
            (HTTPResponse(status: 302, headers: ["Location": "com.example.app:/callback?error=access_denied&error_description=user+denied"]),
             .invalidRequest(description: "access_denied: user denied")),
            (json(["error": "invalid_client", "error_description": "client authentication failed"], status: 401), .clientRejected),
            (json(["error": "invalid_request", "error_description": "redirect_uri is not registered for this client"], status: 400),
             .invalidConfiguration("redirect_uri is not registered for this client")),
        ]
        for testCase in cases {
            let transport = ScriptedTransport([json(["auth_ticket": "ticket-1"]), testCase.response])
            let client = try makeClient(transport: transport)
            await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == testCase.expected }
        }
    }

    func testStateMismatchIsRejectedBeforeTheTokenRequest() async throws {
        let transport = hostedLoginResponder(authorize: { _ in
            HTTPResponse(status: 302, headers: ["Location": "com.example.app:/callback?code=code-1&state=forged"])
        })
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .invalidState }
        XCTAssertEqual(transport.requests.count, 2)
        XCTAssertNil(client.currentSession())
    }

    func testNonceMismatchIsRejectedAndNothingIsStored() async throws {
        let transport = hostedLoginResponder(token: { _ in
            tokenResponse(idToken: fakeJWT(payload: ["sub": "user-1", "aud": "gcid_test", "nonce": "injected"]))
        })
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .invalidState }
        XCTAssertNil(client.currentSession())
    }

    func testCodeExchangeFailureIsAuthTicketRejected() async throws {
        let transport = hostedLoginResponder(token: { _ in
            json(["error": "invalid_grant", "error_description": "authorization code expired"], status: 400)
        })
        let client = try makeClient(transport: transport)
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .authTicketRejected }
    }

    func testConsentRequiredIsSurfacedAndApprovalCompletesSignIn() async throws {
        let transport = ScriptedTransport { request in
            switch (request.method, request.url.path) {
            case ("POST", "/api/v1/auth/verify"):
                return json(["auth_ticket": "ticket-1"])
            case ("GET", "/oauth/authorize"):
                let query = query(request)
                if query["consent_challenge"] == nil {
                    return json([
                        "status": "consent_required",
                        "consent_url": "/oauth/authorize?client_id=gcid_test&consent_challenge=ch-1&state=\(query["state"] ?? "")",
                        "client_id": "gcid_test",
                        "client_name": "Veridica",
                        "requested_scopes": ["openid", "profile", "offline_access", "admin"],
                        "state": query["state"] ?? "",
                    ])
                }
                return HTTPResponse(status: 302, headers: ["Location": "com.example.app:/callback?code=code-2&state=\(query["state"] ?? "")"])
            default:
                return tokenResponse()
            }
        }
        let client = try makeClient(transport: transport)

        let first = try await client.signIn(username: "ada", password: "x")
        guard case .consentRequired(let consent) = first else {
            return XCTFail("expected .consentRequired, got \(first)")
        }
        XCTAssertEqual(consent.clientID, "gcid_test")
        XCTAssertEqual(consent.clientName, "Veridica")
        XCTAssertEqual(consent.requestedScopes, ["openid", "profile", "offline_access", "admin"])
        XCTAssertEqual(consent.consentURL.absoluteString, "https://auth.example.test/oauth/authorize?client_id=gcid_test&consent_challenge=ch-1&state=\(query(transport.requests[1])["state"] ?? "")")
        XCTAssertNil(client.currentSession())

        let session = try await client.approveConsent(consent)
        XCTAssertEqual(session.accessToken, "access-1")
        XCTAssertEqual(transport.requests.count, 4)
        // The approval request is the consent URL, again without following redirects.
        XCTAssertEqual(transport.requests[2].url, consent.consentURL)
        XCTAssertEqual(transport.requests[2].method, "GET")
        XCTAssertFalse(transport.requests[2].followRedirects)
        // The code is exchanged with the SAME verifier whose challenge opened the flow.
        XCTAssertEqual(formBody(transport.requests[3])["code"], "code-2")
        XCTAssertEqual(
            PKCE.challenge(for: formBody(transport.requests[3])["code_verifier"] ?? ""),
            query(transport.requests[1])["code_challenge"]
        )
        XCTAssertEqual(client.currentSession(), session)
    }

    func testConsentCanBeApprovedAutomatically() async throws {
        let transport = ScriptedTransport { request in
            switch (request.method, request.url.path) {
            case ("POST", "/api/v1/auth/verify"):
                return json(["auth_ticket": "ticket-1"])
            case ("GET", "/oauth/authorize"):
                let query = query(request)
                if query["consent_challenge"] == nil {
                    return json(["status": "consent_required", "consent_url": "/oauth/authorize?consent_challenge=ch-1&state=\(query["state"] ?? "")"])
                }
                return HTTPResponse(status: 302, headers: ["Location": "com.example.app:/callback?code=code-2&state=\(query["state"] ?? "")"])
            default:
                return tokenResponse()
            }
        }
        let client = try makeClient(transport: transport, config: makeConfig(automaticallyApproveConsent: true))
        let result = try await client.signIn(username: "ada", password: "x")
        let session = try XCTUnwrap(signedIn(result))
        XCTAssertEqual(session.accessToken, "access-1")
        XCTAssertEqual(transport.requests.count, 4)
    }

    func testTransportFailureIsNetworkError() async throws {
        let client = try makeClient(transport: ScriptedTransport([]))
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) {
            guard case .network = $0 else { return false }
            return true
        }
    }

    func testIDTokenWithTheFlowNonceIsAcceptedAndItsClaimsReadable() async throws {
        // The token endpoint must echo the nonce the SDK sent to /authorize;
        // the responder reads it off the recorded authorize request.
        let nonces = Recorder()
        let transport = ScriptedTransport { request in
            switch (request.method, request.url.path) {
            case ("POST", "/api/v1/auth/verify"):
                return json(["auth_ticket": "ticket-1"])
            case ("GET", "/oauth/authorize"):
                let query = query(request)
                nonces.append(query["nonce"] ?? "")
                return HTTPResponse(status: 302, headers: ["Location": "com.example.app:/callback?code=code-1&state=\(query["state"] ?? "")"])
            default:
                return tokenResponse(idToken: fakeJWT(payload: ["sub": "user-1", "aud": "gcid_test", "nonce": nonces.values.first ?? ""]))
            }
        }
        let client = try makeClient(transport: transport)
        let result = try await client.signIn(username: "ada", password: "x")
        let session = try XCTUnwrap(signedIn(result))
        XCTAssertEqual(nonces.values.count, 1)
        XCTAssertEqual(session.idTokenClaims?.subject, "user-1")
        XCTAssertEqual(session.idTokenClaims?.nonce, nonces.values.first)
        XCTAssertEqual(session.idTokenClaims?.audience, ["gcid_test"])
    }
}
