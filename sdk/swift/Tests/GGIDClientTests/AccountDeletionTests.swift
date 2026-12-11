import Foundation
import XCTest
@testable import GGIDClient

// Account deletion: with the password, and - for an account that a social
// sign-in made - with a fresh Sign in with Apple authorization.

final class AccountDeletionTests: XCTestCase {
    private let sheetCode = ScriptedNativeSession(GGIDAppleSignInCredential(authorizationCode: "SHEET-CODE"))

    private func signedInClient(
        responses: [HTTPResponse],
        native: ScriptedNativeSession? = nil
    ) throws -> (client: GGIDClient, store: InMemorySessionStore, transport: ScriptedTransport) {
        let store = InMemorySessionStore(initialSession: makeSession(expiresIn: 3600))
        let transport = ScriptedTransport(responses)
        let client = try GGIDClient(
            config: makeConfig(),
            sessionStore: store,
            transport: transport,
            nativeAuthorizationSession: native ?? sheetCode,
            webAuthenticationSession: ScriptedWebSession(failing: GGIDError.socialSignInUnavailable)
        )
        return (client, store, transport)
    }

    private static let deleted = json(["deleted": true, "message": "Account scheduled for deletion. All sessions revoked."])

    func testAnAccountWithoutAPasswordIsDeletedWithTheSheetCode() async throws {
        let (client, store, transport) = try signedInClient(responses: [Self.deleted])

        try await client.deleteAccount()

        let request = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(request.method, "POST")
        XCTAssertTrue(request.url.path.hasSuffix("/api/v1/auth/account/delete"))
        XCTAssertEqual(request.headers["Authorization"], "Bearer stored-access")
        let body = jsonBody(request)
        XCTAssertEqual(body["confirm"] as? String, "DELETE")
        XCTAssertEqual(body["apple_code"] as? String, "SHEET-CODE", "the code of the sheet shown for this request")
        XCTAssertEqual(body["client_id"] as? String, client.config.clientID, "the client names the Apple client the code was issued for")
        XCTAssertNil(body["password"])
        XCTAssertEqual(sheetCode.started, 1)
        XCTAssertNil(store.loadSession(), "the session of a deleted account is gone")
    }

    func testAnAccountWithAPasswordIsDeletedWithIt() async throws {
        let (client, store, transport) = try signedInClient(responses: [Self.deleted])

        try await client.deleteAccount(password: "correct horse battery staple")

        let body = jsonBody(try XCTUnwrap(transport.requests.first))
        XCTAssertEqual(body["password"] as? String, "correct horse battery staple")
        XCTAssertEqual(body["confirm"] as? String, "DELETE")
        XCTAssertNil(body["apple_code"])
        XCTAssertEqual(sheetCode.started, 0, "a password proof never shows the sheet")
        XCTAssertNil(store.loadSession())
    }

    func testDeletionFailuresAreToldApartByTheStableCode() async throws {
        let cases: [(response: HTTPResponse, error: GGIDError)] = [
            // The sheet was shown for another Apple Account than the account's own.
            (apiError(401, code: "unauthorized", message: "the Apple Account does not belong to this account").withErrorCode("apple_verification_failed"),
             .socialSignInFailed(code: "apple_verification_failed", description: nil)),
            // The account has no password: no password can prove it.
            (apiError(400, code: "bad_request", message: "this account has no password").withErrorCode("password_not_set"),
             .reauthenticationRequired),
            (apiError(400, code: "bad_request", message: "password or apple_code is required").withErrorCode("reauth_required"),
             .reauthenticationRequired),
            (apiError(401, code: "unauthorized", message: "password verification failed").withErrorCode("password_verification_failed"),
             .invalidCredentials(remainingAttempts: nil)),
            (apiError(403, code: "forbidden", message: "native sign-in is not enabled for this client").withErrorCode("native_not_enabled"),
             .socialSignInUnavailable),
            (apiError(400, code: "bad_request", message: "the authorization code was rejected").withErrorCode("invalid_code"),
             .socialSignInFailed(code: "invalid_code", description: nil)),
            (apiError(429, code: "rate_limited", message: "slow down"), .rateLimited(retryAfter: nil)),
            // The service's own envelopes, as the local end-to-end run answered
            // them on 2026-12-11. The inner code of a refused proof is the one
            // a lost session carries, so the stable code is what tells them apart.
            (apiError(401, code: "unauthenticated", message: "the Apple Account does not belong to this account").withErrorCode("apple_verification_failed"),
             .socialSignInFailed(code: "apple_verification_failed", description: nil)),
            (apiError(400, code: "invalid_argument", message: "the authorization code was rejected").withErrorCode("invalid_code"),
             .socialSignInFailed(code: "invalid_code", description: nil)),
        ]
        for (response, expected) in cases {
            let (client, store, transport) = try signedInClient(responses: [response])

            // Whichever proof was given, the answer is read the same way.
            do {
                _ = try await client.deleteAccount(password: "hunter2")
                XCTFail("a deletion the service refused succeeded; wanted \(expected)")
            } catch let error as GGIDError {
                XCTAssertTrue(error == expected, "got \(error), want \(expected)")
            }
            XCTAssertNotNil(store.loadSession(), "a deletion that did not happen keeps the session")
            XCTAssertEqual(jsonBody(try XCTUnwrap(transport.requests.first))["confirm"] as? String, "DELETE")
        }
    }

    func testASessionTheServiceRejectsIsForgotten() async throws {
        let (client, store, _) = try signedInClient(responses: [apiError(401, code: "unauthorized", message: "authentication required")])

        await assertThrows({ _ = try await client.deleteAccount(password: "hunter2") }, { $0 == .sessionExpired })
        XCTAssertNil(store.loadSession())
    }

    func testACancelledSheetDeletesNothing() async throws {
        let (client, store, transport) = try signedInClient(responses: [], native: ScriptedNativeSession(failing: GGIDError.socialSignInCancelled))

        await assertThrows({ _ = try await client.deleteAccount() }, { $0 == .socialSignInCancelled })
        XCTAssertTrue(transport.requests.isEmpty, "nothing is sent without the sheet's code")
        XCTAssertNotNil(store.loadSession())
    }

    func testDeletionNeedsASession() async throws {
        let transport = ScriptedTransport([])
        let client = try GGIDClient(
            config: makeConfig(),
            sessionStore: InMemorySessionStore(),
            transport: transport,
            nativeAuthorizationSession: sheetCode,
            webAuthenticationSession: ScriptedWebSession(failing: GGIDError.socialSignInUnavailable)
        )

        await assertThrows({ _ = try await client.deleteAccount() }, { $0 == .sessionExpired })
        await assertThrows({ _ = try await client.deleteAccount(password: "hunter2") }, { $0 == .sessionExpired })
        XCTAssertTrue(transport.requests.isEmpty)
    }
}

private extension HTTPResponse {
    /// The deletion endpoint's answers: the usual envelope, with the stable
    /// code beside it.
    func withErrorCode(_ code: String) -> HTTPResponse {
        var body = (try? JSONSerialization.jsonObject(with: body)) as? [String: Any] ?? [:]
        body["error_code"] = code
        return HTTPResponse(status: status, headers: headers, body: try! JSONSerialization.data(withJSONObject: body))
    }
}
