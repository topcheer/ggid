import Foundation
import XCTest
@testable import GGIDClient

final class PasswordGrantFlowTests: XCTestCase {
    private func makePasswordClient(_ responses: [HTTPResponse], store: SessionStoring = InMemorySessionStore()) throws -> (GGIDClient, ScriptedTransport) {
        let transport = ScriptedTransport(responses)
        let client = try makeClient(transport: transport, config: makeConfig(flow: .passwordGrant), store: store)
        return (client, transport)
    }

    func testHappyPathIsASingleTokenRequest() async throws {
        let store = InMemorySessionStore()
        let (client, transport) = try makePasswordClient([tokenResponse(refresh: "refresh-9", scope: "openid profile offline_access")], store: store)

        let result = try await client.signIn(username: "ada", password: "p@ss w0rd&x")
        let session = try XCTUnwrap(signedIn(result))

        XCTAssertEqual(transport.requests.count, 1)
        let request = transport.requests[0]
        XCTAssertEqual(request.method, "POST")
        XCTAssertEqual(request.url.absoluteString, "https://auth.example.test/oauth/token")
        XCTAssertEqual(request.headers["Content-Type"], "application/x-www-form-urlencoded")
        XCTAssertEqual(request.headers["X-Tenant-ID"], "11111111-1111-1111-1111-111111111111")
        XCTAssertEqual(formBody(request), [
            "grant_type": "password",
            "username": "ada",
            "password": "p@ss w0rd&x",
            "client_id": "gcid_test",
            "scope": "openid profile offline_access",
        ])
        XCTAssertEqual(session.accessToken, "access-1")
        XCTAssertEqual(session.refreshToken, "refresh-9")
        XCTAssertEqual(store.loadSession(), session)
    }

    func testMFARequiredThenCodeCompletesSignIn() async throws {
        let (client, transport) = try makePasswordClient([
            json(["error": "mfa_required", "error_description": "multi-factor authentication is required"], status: 400),
            tokenResponse(),
        ])

        let first = try await client.signIn(username: "ada", password: "right")
        guard case .mfaRequired(let challenge) = first else {
            return XCTFail("expected .mfaRequired, got \(first)")
        }
        XCTAssertFalse(challenge.enrollmentRequired)
        XCTAssertNil(client.currentSession())

        let mfaResult = try await client.verifyMFA(challenge, code: "123456")
        let session = try XCTUnwrap(signedIn(mfaResult))
        XCTAssertEqual(session.accessToken, "access-1")
        let second = formBody(transport.requests[1])
        XCTAssertEqual(second["mfa_code"], "123456")
        XCTAssertEqual(second["password"], "right")
    }

    func testPolicyRequiresEnrollment() async throws {
        let (client, _) = try makePasswordClient([
            json(["error": "mfa_required", "error_description": "mfa required by policy but no verified device: strict"], status: 400),
        ])
        let result = try await client.signIn(username: "ada", password: "right")
        guard case .mfaRequired(let challenge) = result else {
            return XCTFail("expected .mfaRequired, got \(result)")
        }
        XCTAssertTrue(challenge.enrollmentRequired)
    }

    func testWrongMFACodeAfterTheChallenge() async throws {
        let (client, _) = try makePasswordClient([
            json(["error": "invalid_grant", "error_description": "authentication failed"], status: 400),
        ])
        let challenge = GGIDClient.MFAChallenge(username: "ada", enrollmentRequired: false, methods: ["totp"], password: "right")
        await assertThrows({ try await client.verifyMFA(challenge, code: "000000") }) { $0 == .invalidMFACode }
    }

    func testWrongPasswordIsInvalidCredentials() async throws {
        // NOTE: the server also answers this way for a client without the
        // `password` grant type ("client does not support password grant" is
        // collapsed into invalid_grant / authentication failed).
        let (client, _) = try makePasswordClient([
            json(["error": "invalid_grant", "error_description": "authentication failed"], status: 400),
        ])
        await assertThrows({ try await client.signIn(username: "ada", password: "wrong") }) { $0 == .invalidCredentials(remainingAttempts: nil) }
    }

    func testUnknownClientIsClientRejected() async throws {
        let (client, _) = try makePasswordClient([
            json(["error": "invalid_client", "error_description": "client authentication failed"], status: 401),
        ])
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .clientRejected }
    }

    func testServerErrorAndRateLimitMap() async throws {
        let (server, _) = try makePasswordClient([json(["error": "server_error"], status: 500)])
        await assertThrows({ try await server.signIn(username: "ada", password: "x") }) { $0 == .serverError(status: 500, requestID: nil) }

        let (limited, _) = try makePasswordClient([HTTPResponse(status: 429, headers: ["Retry-After": "5"])])
        await assertThrows({ try await limited.signIn(username: "ada", password: "x") }) { $0 == .rateLimited(retryAfter: 5) }
    }

    func testGarbledSuccessIsInvalidResponse() async throws {
        let (client, _) = try makePasswordClient([HTTPResponse(status: 200)])
        await assertThrows({ try await client.signIn(username: "ada", password: "x") }) { $0 == .invalidResponse }
    }
}
