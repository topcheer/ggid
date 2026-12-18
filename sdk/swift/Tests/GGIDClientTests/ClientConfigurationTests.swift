import Foundation
import XCTest
@testable import GGIDClient

final class ClientConfigurationTests: XCTestCase {
    func testProductionPresetUsesDocumentedEndpoints() {
        let config = GGIDConfig.production(clientID: "gcid_x", tenantID: "t", flow: .passwordGrant)
        XCTAssertEqual(config.issuer.absoluteString, "https://auth.ggid.dev")
        XCTAssertEqual(config.endpoints.authorize.absoluteString, "https://auth.ggid.dev/oauth/authorize")
        XCTAssertEqual(config.endpoints.token.absoluteString, "https://auth.ggid.dev/oauth/token")
        XCTAssertEqual(config.endpoints.revoke.absoluteString, "https://auth.ggid.dev/oauth/revoke")
        XCTAssertEqual(config.endpoints.verify.absoluteString, "https://auth.ggid.dev/api/v1/auth/verify")
        XCTAssertEqual(config.endpoints.register.absoluteString, "https://auth.ggid.dev/api/v1/auth/register")
        XCTAssertEqual(config.endpoints.userinfo.absoluteString, "https://auth.ggid.dev/api/v1/oauth/userinfo")
        XCTAssertEqual(config.scopeString, "openid profile email offline_access")
        XCTAssertNil(config.redirectURI)
        XCTAssertEqual(GGIDConfig(issuer: testIssuer, clientID: "c", tenantID: "t", flow: .authorizationCode(redirectURI: "app:/cb")).redirectURI, "app:/cb")
    }

    func testValidationAcceptsWorkingConfigurations() {
        XCTAssertTrue(makeConfig().validate().isEmpty)
        XCTAssertTrue(GGIDConfig(issuer: testIssuer, clientID: "c", tenantID: "t", flow: .passwordGrant).validate().isEmpty)
        XCTAssertTrue(GGIDConfig(issuer: URL(string: "http://localhost:8080")!, clientID: "c", tenantID: "t", flow: .passwordGrant).validate().isEmpty)
        XCTAssertTrue(GGIDConfig(issuer: URL(string: "http://127.0.0.1:8080/")!, clientID: "c", tenantID: "t", flow: .passwordGrant).validate().isEmpty)
    }

    func testValidationRejectsUnusableConfigurations() {
        func problems(
            issuer: URL = testIssuer, clientID: String = "c", tenantID: String = "t",
            scopes: [String] = ["openid"], flow: SignInFlow = .passwordGrant
        ) -> [String] {
            GGIDConfig(issuer: issuer, clientID: clientID, tenantID: tenantID, scopes: scopes, flow: flow).validate()
        }
        XCTAssertTrue(problems(clientID: " ").contains { $0.contains("clientID") })
        XCTAssertTrue(problems(tenantID: "").contains { $0.contains("tenantID") })
        XCTAssertTrue(problems(scopes: []).contains { $0.contains("scopes") })
        XCTAssertTrue(problems(scopes: ["openid", "a b"]).contains { $0.contains("scopes") })
        XCTAssertTrue(problems(issuer: URL(string: "http://auth.example.test")!).contains { $0.contains("https") })
        XCTAssertTrue(problems(issuer: URL(string: "ftp://auth.example.test")!).contains { $0.contains("https") })
        XCTAssertTrue(problems(issuer: URL(string: "https://auth.example.test/?x=1")!).contains { $0.contains("query") })
        XCTAssertTrue(problems(flow: .authorizationCode(redirectURI: "")).contains { $0.contains("redirect URI") })
        XCTAssertTrue(problems(flow: .authorizationCode(redirectURI: "app:/cb x")).contains { $0.contains("redirect URI") })
    }

    func testInitThrowsOnInvalidConfiguration() {
        let bad = GGIDConfig(issuer: testIssuer, clientID: "", tenantID: "t", flow: .passwordGrant)
        XCTAssertThrowsError(try GGIDClient(config: bad, sessionStore: InMemorySessionStore(), transport: ScriptedTransport([]))) { error in
            guard case GGIDError.invalidConfiguration(let reason) = error else {
                return XCTFail("\(error)")
            }
            XCTAssertTrue(reason.contains("clientID"))
        }
    }

    func testClientForAnotherTenantIgnoresStoredSession() throws {
        let store = InMemorySessionStore(initialSession: makeSession(expiresIn: 600, tenantID: "other-tenant"))
        let client = try makeClient(transport: ScriptedTransport([]), store: store)
        XCTAssertNil(client.currentSession())
    }

    func testMessagesNeverLeakInternals() {
        let underlying = NSError(
            domain: "NSURLErrorDomain", code: -1009,
            userInfo: [NSLocalizedDescriptionKey: "dial tcp 10.0.0.5:5432: connection refused"]
        )
        let samples: [GGIDError] = [
            .network(underlying: underlying),
            .storage(underlying: underlying),
            .serverError(status: 503, requestID: "req-1"),
            .invalidRequest(description: "authentication failed"),
            .invalidConfiguration("redirect URI missing"),
        ]
        for error in samples {
            XCTAssertFalse(error.errorDescription?.contains("10.0.0.5") ?? true)
            XCTAssertFalse(error.errorDescription?.contains("connection refused") ?? true)
        }
        XCTAssertEqual(samples[0].underlyingError as? NSError, underlying)
        XCTAssertEqual(samples[1].underlyingError as? NSError, underlying)
        XCTAssertEqual(samples[2].requestID, "req-1")
        XCTAssertEqual(GGIDError.rateLimited(retryAfter: 30).retryAfter, 30)
        XCTAssertEqual(GGIDError.accountLocked(retryAfter: nil).code, .accountLocked)
        XCTAssertEqual(GGIDError.invalidCredentials(remainingAttempts: nil).code, .invalidCredentials)
        XCTAssertEqual(GGIDError.featureUnavailable("x").code.rawValue, "feature_unavailable")
    }
}
