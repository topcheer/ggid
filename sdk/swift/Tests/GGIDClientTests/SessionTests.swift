import Foundation
import XCTest
@testable import GGIDClient

final class SessionTests: XCTestCase {
    func testExpiryBoundaries() {
        let now = Date()
        let fresh = makeSession(expiresIn: 3600)
        XCTAssertFalse(fresh.isExpired)
        XCTAssertFalse(fresh.isExpiring())
        XCTAssertTrue(fresh.isExpiring(within: 7200))

        let almost = makeSession(expiresIn: 30)
        XCTAssertTrue(almost.isExpiring())
        XCTAssertFalse(almost.isExpired)

        let exact = Session(accessToken: "a", refreshToken: nil, idToken: nil, expiresAt: now, scope: nil, clientID: "c", tenantID: "t")
        XCTAssertTrue(exact.isExpired(at: now))
        XCTAssertFalse(exact.isExpired(at: now.addingTimeInterval(-1)))
    }

    // The ID token has a lifetime of its own; it can be dead while the
    // access token is not.
    func testIDTokenExpiryBoundaries() {
        let now = Date()
        func session(_ idToken: String?) -> Session {
            Session(accessToken: "a", refreshToken: nil, idToken: idToken,
                    expiresAt: now.addingTimeInterval(3600), scope: nil, clientID: "c", tenantID: "t")
        }

        // Without an ID token, or with one whose exp cannot be read, the
        // access token decides alone.
        let unreadable: [String?] = [nil, "not-a-jwt", fakeJWT(payload: ["sub": "u"])]
        for token in unreadable {
            let s = session(token)
            XCTAssertFalse(s.isIDTokenExpired, "\(String(describing: token))")
            XCTAssertFalse(s.isIDTokenExpiring(within: 600, now: now), "\(String(describing: token))")
        }

        let live = session(fakeIDToken(expiresIn: 300))
        XCTAssertFalse(live.isIDTokenExpired)
        XCTAssertFalse(live.isIDTokenExpiring(now: now))
        XCTAssertTrue(live.isIDTokenExpiring(within: 600, now: now))

        let almost = session(fakeIDToken(expiresIn: 30))
        XCTAssertTrue(almost.isIDTokenExpiring(now: now))
        XCTAssertFalse(almost.isIDTokenExpired)

        let dead = session(fakeIDToken(expiresIn: -1))
        XCTAssertTrue(dead.isIDTokenExpired)
        XCTAssertFalse(dead.isExpired)
    }

    func testIDTokenClaimsAreDecoded() {
        let jwt = fakeJWT(payload: [
            "sub": "user-1", "aud": ["gcid_test", "aud2"], "iss": "https://auth.example.test",
            "email": "ada@example.test", "email_verified": true, "tenant_id": "t-1", "nonce": "n-1",
            "iat": 1_700_000_000, "exp": 1_700_000_900, "name": "Ada",
        ])
        let session = Session(accessToken: "a", refreshToken: nil, idToken: jwt, expiresAt: Date(), scope: nil, clientID: "c", tenantID: "t")
        let claims = session.idTokenClaims
        XCTAssertEqual(claims?.subject, "user-1")
        XCTAssertEqual(claims?.audience, ["gcid_test", "aud2"])
        XCTAssertEqual(claims?.issuer, "https://auth.example.test")
        XCTAssertEqual(claims?.email, "ada@example.test")
        XCTAssertEqual(claims?.emailVerified, true)
        XCTAssertEqual(claims?.tenantID, "t-1")
        XCTAssertEqual(claims?.nonce, "n-1")
        XCTAssertEqual(claims?.issuedAt, Date(timeIntervalSince1970: 1_700_000_000))
        XCTAssertEqual(claims?.name, "Ada")

        let single = fakeJWT(payload: ["sub": "u", "aud": "only", "tid": "tenant-2"])
        XCTAssertEqual(IDTokenClaims.decode(from: single)?.audience, ["only"])
        XCTAssertEqual(IDTokenClaims.decode(from: single)?.tenantID, "tenant-2")
    }

    func testMalformedIDTokensYieldNoClaims() {
        for token in ["", "not-a-jwt", "a.b", "a.!!!.c"] {
            XCTAssertNil(IDTokenClaims.decode(from: token), token)
        }
        XCTAssertNil(IDTokenClaims.decode(from: fakeJWT(payload: ["name": "x"])), "payload without sub")
        XCTAssertNil(makeSession(expiresIn: 60).idTokenClaims)
    }

    func testSessionRoundTripsThroughJSON() throws {
        let session = makeSession(expiresIn: 600, idToken: "idt")
        let data = try JSONEncoder().encode(session)
        let decoded = try JSONDecoder().decode(Session.self, from: data)
        XCTAssertEqual(decoded, session)
    }

    func testInMemoryStoreLifecycle() throws {
        let store = InMemorySessionStore()
        XCTAssertNil(store.loadSession())
        let session = makeSession(expiresIn: 60)
        try store.saveSession(session)
        XCTAssertEqual(store.loadSession(), session)
        store.clearSession()
        XCTAssertNil(store.loadSession())
    }

    func testUserProfileParsing() {
        let profile = UserProfile(json: [
            "sub": "u1", "name": "Ada", "email": "ada@example.test", "email_verified": "true",
            "preferred_username": "ada", "tenant_id": "t1",
        ])
        XCTAssertEqual(profile?.subject, "u1")
        XCTAssertEqual(profile?.name, "Ada")
        XCTAssertEqual(profile?.emailVerified, true)
        XCTAssertEqual(profile?.preferredUsername, "ada")
        XCTAssertEqual(profile?.tenantID, "t1")

        XCTAssertEqual(UserProfile(json: ["sub": "u", "email_verified": false])?.emailVerified, false)
        XCTAssertEqual(UserProfile(json: ["sub": "u", "email_verified": "false"])?.emailVerified, false)
        XCTAssertNil(UserProfile(json: ["sub": "u"])?.emailVerified)
        XCTAssertNil(UserProfile(json: ["email": "x"]))
        XCTAssertNil(UserProfile(json: ["sub": 42]))
    }

    func testTokenResponseAcceptsNumberOrStringExpiresIn() throws {
        let numeric = try JSONDecoder().decode(TokenResponse.self, from: tokenResponse().body)
        XCTAssertEqual(numeric.expiresIn, 900)
        XCTAssertEqual(numeric.refreshToken, "refresh-1")
        XCTAssertEqual(numeric.scope, "openid profile offline_access")

        let textual = try JSONDecoder().decode(TokenResponse.self, from: json(["access_token": "a", "expires_in": "3600"]).body)
        XCTAssertEqual(textual.expiresIn, 3600)
        XCTAssertNil(textual.refreshToken)

        let missing = try JSONDecoder().decode(TokenResponse.self, from: json(["access_token": "a"]).body)
        XCTAssertEqual(missing.expiresIn, 0)
    }
}
