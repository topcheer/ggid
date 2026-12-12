import Foundation
import XCTest
@testable import GGIDClient

final class SessionManagementTests: XCTestCase {
    private func makeStoredClient(
        session: Session?,
        responses: [HTTPResponse] = []
    ) throws -> (GGIDClient, ScriptedTransport, InMemorySessionStore) {
        let store = InMemorySessionStore(initialSession: session)
        let transport = ScriptedTransport(responses)
        let client = try makeClient(transport: transport, store: store)
        return (client, transport, store)
    }

    func testFreshSessionIsReturnedWithoutARequest() async throws {
        let stored = makeSession(expiresIn: 3600)
        let (client, transport, _) = try makeStoredClient(session: stored)
        let session = try await client.validSession()
        XCTAssertEqual(session, stored)
        XCTAssertTrue(transport.requests.isEmpty)
    }

    func testExplicitRefreshRotatesEvenWhenTheSessionIsFresh() async throws {
        let (client, transport, store) = try makeStoredClient(
            session: makeSession(expiresIn: 3600),
            responses: [tokenResponse(access: "access-2", refresh: "refresh-2", expiresIn: 3600)]
        )
        let session = try await client.refresh()
        XCTAssertEqual(session.accessToken, "access-2")
        XCTAssertEqual(store.loadSession()?.refreshToken, "refresh-2")
        XCTAssertEqual(transport.requests.count, 1)
        XCTAssertEqual(formBody(transport.requests[0])["refresh_token"], "refresh-1")
    }

    func testExpiringSessionIsRefreshedAndRotatedTokenPersisted() async throws {
        let stored = makeSession(expiresIn: 30, refresh: "refresh-1")
        let (client, transport, store) = try makeStoredClient(
            session: stored,
            responses: [tokenResponse(access: "access-2", refresh: "refresh-2", expiresIn: 3600)]
        )

        let session = try await client.validSession()

        XCTAssertEqual(session.accessToken, "access-2")
        XCTAssertEqual(session.refreshToken, "refresh-2")
        XCTAssertEqual(store.loadSession()?.refreshToken, "refresh-2")
        XCTAssertEqual(transport.requests.count, 1)
        let request = transport.requests[0]
        XCTAssertEqual(request.url.absoluteString, "https://auth.example.test/oauth/token")
        XCTAssertEqual(request.headers["X-Tenant-ID"], "11111111-1111-1111-1111-111111111111")
        XCTAssertEqual(formBody(request), [
            "grant_type": "refresh_token",
            "refresh_token": "refresh-1",
            "client_id": "gcid_test",
            // The scopes the session was granted (see makeSession).
            "scope": "openid profile offline_access",
        ])
        XCTAssertNil(request.headers["Authorization"])
    }

    // MARK: - the ID token's own lifetime

    private func storedSession(idTokenExpiresIn seconds: TimeInterval) -> Session {
        makeSession(expiresIn: 3600, refresh: "refresh-1", idToken: fakeIDToken(expiresIn: seconds))
    }

    // The access token is good for an hour; the ID token is dead. A relying
    // party that validates it refuses the session, so it is refreshed.
    func testExpiredIDTokenIsRefreshedWhileTheAccessTokenIsStillValid() async throws {
        let fresh = fakeIDToken(expiresIn: 3600)
        let (client, transport, store) = try makeStoredClient(
            session: storedSession(idTokenExpiresIn: -60),
            responses: [tokenResponse(access: "access-2", refresh: "refresh-2", idToken: fresh, expiresIn: 900)]
        )

        let session = try await client.validSession()

        XCTAssertEqual(session.accessToken, "access-2")
        XCTAssertEqual(session.idToken, fresh)
        XCTAssertEqual(store.loadSession()?.idToken, fresh)
        XCTAssertEqual(transport.requests.count, 1)
    }

    func testIDTokenInsideTheRefreshWindowIsRefreshed() async throws {
        let (client, transport, _) = try makeStoredClient(
            session: storedSession(idTokenExpiresIn: 30),
            responses: [tokenResponse(access: "access-2")]
        )
        _ = try await client.validSession()
        XCTAssertEqual(transport.requests.count, 1)
    }

    func testFreshIDTokenNeedsNoRequest() async throws {
        let stored = storedSession(idTokenExpiresIn: 3600)
        let (client, transport, _) = try makeStoredClient(session: stored)
        let session = try await client.validSession()
        XCTAssertEqual(session, stored)
        XCTAssertTrue(transport.requests.isEmpty)
    }

    // Sessions without an ID token (social hand-off, password grant) are
    // judged by the access token, as before.
    func testSessionWithoutIDTokenIsJudgedByTheAccessTokenAlone() async throws {
        let (client, transport, _) = try makeStoredClient(session: makeSession(expiresIn: 3600))
        _ = try await client.validSession()
        XCTAssertTrue(transport.requests.isEmpty)

        let (client2, transport2, _) = try makeStoredClient(
            session: makeSession(expiresIn: 30),
            responses: [tokenResponse(access: "access-2", idToken: nil)]
        )
        let session = try await client2.validSession()
        XCTAssertEqual(session.accessToken, "access-2")
        XCTAssertEqual(transport2.requests.count, 1)
    }

    // No refresh token: nothing can mint a fresh ID token, so the session is
    // over rather than handed back with an ID token nobody will accept.
    func testExpiredIDTokenWithoutRefreshTokenEndsTheSession() async throws {
        let dead = Session(
            accessToken: "a", refreshToken: nil, idToken: fakeIDToken(expiresIn: -1),
            expiresAt: Date().addingTimeInterval(3600), scope: nil,
            clientID: "gcid_test", tenantID: "11111111-1111-1111-1111-111111111111"
        )
        let (client, transport, store) = try makeStoredClient(session: dead)
        await assertThrows({ try await client.validSession() }) { $0 == .sessionExpired }
        XCTAssertNil(store.loadSession())
        XCTAssertTrue(transport.requests.isEmpty)
    }

    // The refresh names the scopes the session was granted, and the
    // configured ones for a session that recorded none: a server that reads
    // a scope-less refresh as "no scope" issues no ID token then.
    func testRefreshNamesTheGrantedScope() async throws {
        let (client, transport, _) = try makeStoredClient(
            session: makeSession(expiresIn: 30),
            responses: [tokenResponse(access: "access-2")]
        )
        _ = try await client.validSession()
        XCTAssertEqual(formBody(transport.requests[0])["scope"], "openid profile offline_access")

        let unscoped = Session(
            accessToken: "a", refreshToken: "refresh-1", idToken: nil,
            expiresAt: Date().addingTimeInterval(30), scope: nil,
            clientID: "gcid_test", tenantID: "11111111-1111-1111-1111-111111111111"
        )
        let (client2, transport2, _) = try makeStoredClient(
            session: unscoped,
            responses: [tokenResponse(access: "access-2")]
        )
        _ = try await client2.validSession()
        XCTAssertEqual(formBody(transport2.requests[0])["scope"], makeConfig().scopeString)
    }

    func testRefreshKeepsTheRefreshTokenWhenTheServerDoesNotRotate() async throws {
        let stored = makeSession(expiresIn: 30, refresh: "refresh-1")
        let (client, _, store) = try makeStoredClient(
            session: stored,
            responses: [tokenResponse(access: "access-2", refresh: nil, idToken: nil)]
        )
        let session = try await client.refresh()
        XCTAssertEqual(session.accessToken, "access-2")
        XCTAssertEqual(session.refreshToken, "refresh-1")
        XCTAssertEqual(session.idToken, stored.idToken)
        XCTAssertEqual(store.loadSession(), session)
    }

    func testRevokedRefreshTokenEndsTheSession() async throws {
        let (client, _, store) = try makeStoredClient(
            session: makeSession(expiresIn: 30),
            responses: [json(["error": "invalid_grant", "error_description": "refresh token is revoked"], status: 400)]
        )
        await assertThrows({ try await client.validSession() }) { $0 == .sessionExpired }
        XCTAssertNil(store.loadSession())
    }

    func testMissingSessionIsSessionExpired() async throws {
        let (client, transport, _) = try makeStoredClient(session: nil)
        await assertThrows({ try await client.validSession() }) { $0 == .sessionExpired }
        XCTAssertTrue(transport.requests.isEmpty)
    }

    func testSessionWithoutRefreshTokenCannotBeExtended() async throws {
        // Still valid for a few seconds: returned as-is, no request.
        let (client, transport, store) = try makeStoredClient(session: makeSession(expiresIn: 30, refresh: nil))
        let session = try await client.validSession()
        XCTAssertEqual(session.refreshToken, nil)
        XCTAssertTrue(transport.requests.isEmpty)
        XCTAssertNotNil(store.loadSession())

        // Already expired: signed out locally.
        let expired = Session(
            accessToken: "a", refreshToken: nil, idToken: nil,
            expiresAt: Date().addingTimeInterval(-1), scope: nil,
            clientID: "gcid_test", tenantID: "11111111-1111-1111-1111-111111111111"
        )
        let (client2, _, store2) = try makeStoredClient(session: expired)
        await assertThrows({ try await client2.validSession() }) { $0 == .sessionExpired }
        XCTAssertNil(store2.loadSession())
    }

    func testRefreshFailureKeepsTheSessionWhenTheServerIsDown() async throws {
        let stored = makeSession(expiresIn: 30)
        let (client, _, store) = try makeStoredClient(session: stored, responses: [json(["error": "server_error"], status: 503)])
        await assertThrows({ try await client.validSession() }) { $0 == .serverError(status: 503, requestID: nil) }
        XCTAssertEqual(store.loadSession(), stored)
    }

    func testConcurrentCallersShareOneRefresh() async throws {
        let tokenRequests = Recorder()
        let store = InMemorySessionStore(initialSession: makeSession(expiresIn: 30, refresh: "refresh-1"))
        let transport = ScriptedTransport { request in
            tokenRequests.append(request.url.path)
            return tokenResponse(access: "access-2", refresh: "refresh-2", expiresIn: 3600)
        }
        let client = try makeClient(transport: transport, store: store)

        let tokens = Recorder()
        await withTaskGroup(of: Void.self) { group in
            for _ in 0..<64 {
                group.addTask {
                    if let session = try? await client.validSession() {
                        tokens.append(session.accessToken)
                    }
                }
            }
        }
        XCTAssertEqual(tokenRequests.values.count, 1, "64 callers must produce exactly one token request")
        XCTAssertEqual(tokens.values.count, 64)
        XCTAssertEqual(Set(tokens.values), ["access-2"])
        XCTAssertEqual(store.loadSession()?.refreshToken, "refresh-2")
    }

    func testSignOutRevokesRefreshThenAccessAndClearsTheStore() async throws {
        let (client, transport, store) = try makeStoredClient(
            session: makeSession(expiresIn: 3600, refresh: "refresh-1"),
            responses: [HTTPResponse(status: 200), HTTPResponse(status: 200)]
        )

        let report = await client.signOut()

        XCTAssertEqual(report, SignOutReport(accessTokenRevoked: true, refreshTokenRevoked: true))
        XCTAssertTrue(report.allRevoked)
        XCTAssertNil(store.loadSession())
        XCTAssertEqual(transport.requests.count, 2)

        let refresh = transport.requests[0]
        XCTAssertEqual(refresh.url.absoluteString, "https://auth.example.test/oauth/revoke")
        XCTAssertEqual(formBody(refresh), ["token": "refresh-1", "token_type_hint": "refresh_token", "client_id": "gcid_test"])
        let access = transport.requests[1]
        XCTAssertEqual(formBody(access), ["token": "stored-access", "token_type_hint": "access_token", "client_id": "gcid_test"])
    }

    func testSignOutWithoutSessionMakesNoRequest() async throws {
        let (client, transport, _) = try makeStoredClient(session: nil)
        let report = await client.signOut()
        XCTAssertEqual(report, SignOutReport(accessTokenRevoked: false, refreshTokenRevoked: false))
        XCTAssertTrue(transport.requests.isEmpty)
    }

    func testSignOutOfflineStillClearsTheStoreAndReportsUnconfirmed() async throws {
        let (client, transport, store) = try makeStoredClient(session: makeSession(expiresIn: 3600))
        let report = await client.signOut()
        XCTAssertFalse(report.accessTokenRevoked)
        XCTAssertFalse(report.refreshTokenRevoked)
        XCTAssertNil(store.loadSession())
        // No answer is not a refusal: nothing is retried offline.
        XCTAssertEqual(transport.requests.count, 2)
    }

    func testRevokingAnAlreadyDeadTokenIsNotAnError() async throws {
        let (client, _, _) = try makeStoredClient(
            session: makeSession(expiresIn: 3600),
            responses: [HTTPResponse(status: 200), json(["error": "invalid_request"], status: 400)]
        )
        let first = try await client.revoke("refresh-1", type: "refresh_token")
        let second = try await client.revoke("refresh-1", type: "refresh_token")
        XCTAssertTrue(first)
        XCTAssertFalse(second)
    }

    func testUserProfileUsesTheStoredBearerAndCleansUpOn401() async throws {
        let (client, transport, store) = try makeStoredClient(
            session: makeSession(expiresIn: 3600),
            responses: [
                json(["sub": "user-1", "name": "Ada", "email": "ada@example.test", "email_verified": true, "tenant_id": "t-1"]),
                json(["error": "invalid token"], status: 401),
            ]
        )
        let profile = try await client.userProfile()
        XCTAssertEqual(profile, UserProfile(subject: "user-1", name: "Ada", email: "ada@example.test", emailVerified: true, tenantID: "t-1"))
        XCTAssertEqual(transport.requests[0].method, "GET")
        XCTAssertEqual(transport.requests[0].url.absoluteString, "https://auth.example.test/api/v1/oauth/userinfo")
        XCTAssertEqual(transport.requests[0].headers["Authorization"], "Bearer stored-access")

        await assertThrows({ try await client.userProfile() }) { $0 == .sessionExpired }
        XCTAssertNil(store.loadSession())
    }
}
