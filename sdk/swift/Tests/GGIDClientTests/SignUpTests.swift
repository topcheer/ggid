import Foundation
import XCTest
@testable import GGIDClient

final class SignUpTests: XCTestCase {
    private func makeSignUpClient(_ response: HTTPResponse) throws -> (GGIDClient, ScriptedTransport) {
        let transport = ScriptedTransport([response])
        let client = try makeClient(transport: transport)
        return (client, transport)
    }

    func testCreatedReturnsTheUserID() async throws {
        let (client, transport) = try makeSignUpClient(json(["user_id": "user-42", "username": "ada", "email": "ada@example.test"], status: 201))
        let userID = try await client.signUp(username: "ada", email: "ada@example.test", password: "Str0ng!pass")
        XCTAssertEqual(userID, "user-42")

        let request = transport.requests[0]
        XCTAssertEqual(request.method, "POST")
        XCTAssertEqual(request.url.absoluteString, "https://auth.example.test/api/v1/auth/register")
        XCTAssertEqual(request.headers["Content-Type"], "application/json")
        XCTAssertEqual(request.headers["X-Tenant-ID"], "11111111-1111-1111-1111-111111111111")
        XCTAssertEqual(request.headers["Accept-Language"], "en")
        XCTAssertEqual(jsonBody(request) as NSDictionary, [
            "username": "ada", "email": "ada@example.test", "password": "Str0ng!pass",
            "tenant_id": "11111111-1111-1111-1111-111111111111",
        ] as NSDictionary)
        XCTAssertNil(client.currentSession(), "registration does not sign the user in")
    }

    func testAcceptsAnIDFieldToo() async throws {
        let (client, _) = try makeSignUpClient(json(["id": "user-7"], status: 200))
        let userID = try await client.signUp(username: "a", email: "a@b.c", password: "x")
        XCTAssertEqual(userID, "user-7")
    }

    func testTenantAndInputErrorsMapToTypedErrors() async throws {
        let cases: [(response: HTTPResponse, expected: GGIDError)] = [
            (apiError(403, code: "FORBIDDEN", message: "registration is disabled for this tenant"), .registrationDisabled),
            (apiError(403, code: "FORBIDDEN", message: "email domain is not allowed for self-registration"), .emailDomainNotAllowed),
            (apiError(400, code: "INVALID_ARGUMENT", message: "password too weak"), .weakPassword),
            (apiError(400, code: "INVALID_ARGUMENT", message: "username must be 3-64 characters"), .invalidInput(message: "username must be 3-64 characters")),
            (apiError(409, code: "CONFLICT", message: "credential already exists"), .alreadyExists),
            (apiError(503, code: "UNAVAILABLE", message: "service unavailable", requestID: "req-3"), .serverError(status: 503, requestID: "req-3")),
        ]
        for testCase in cases {
            let (client, _) = try makeSignUpClient(testCase.response)
            await assertThrows({ try await client.signUp(username: "ada", email: "ada@example.test", password: "x") }) { $0 == testCase.expected }
        }
    }
}
