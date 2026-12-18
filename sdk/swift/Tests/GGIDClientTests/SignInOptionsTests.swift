import Foundation
import XCTest
@testable import GGIDClient

// Which sign-in options an app may render: the tenant's connectors, kept to
// the methods the app declared (GGIDConfig.signInMethods).

final class SignInOptionsTests: XCTestCase {
    private let apple = GGIDSocialConnector(id: "apple", name: "Apple", provider: "apple")
    private let google = GGIDSocialConnector(id: "g-1", name: "Google", provider: "google")
    private let okta = GGIDSocialConnector(id: "c-1", name: "Acme Okta", provider: "okta")

    /// The connector list as the tenant endpoint sends it.
    private var connectorList: HTTPResponse {
        HTTPResponse(status: 200, headers: ["Content-Type": "application/json"], body: try! JSONSerialization.data(withJSONObject: [
            "connectors": [
                ["id": "apple", "name": "Apple", "provider": "apple"],
                ["id": "g-1", "name": "Google", "provider": "google"],
                ["id": "c-1", "name": "Acme Okta", "provider": "okta"],
            ],
        ]))
    }

    private func options(_ methods: [GGIDSignInMethod]) async throws -> [GGIDSignInOption] {
        var config = makeConfig()
        config.signInMethods = methods
        let client = try makeClient(transport: ScriptedTransport([connectorList]), config: config)
        return try await client.signInOptions()
    }

    // The owner's case: an app that offers nothing but Sign in with Apple.
    func testAnAppleOnlyAppIsOfferedAppleOnly() async throws {
        let options = try await options([.apple])

        XCTAssertEqual(options, [.social(apple)])
    }

    func testAnEmptyDeclarationAdmitsEverythingTheTenantEnables() async throws {
        let options = try await options([])

        XCTAssertEqual(options, [.password, .social(apple), .social(google), .social(okta)])
        XCTAssertEqual(makeConfig().signInMethods, [], "nothing declared is the default")
    }

    func testEachMethodAdmitsTheConnectorsOfItsFamily() async throws {
        let options = try await options([.password, .google, .enterprise])

        XCTAssertEqual(options, [.password, .social(google), .social(okta)])
    }

    func testAMethodTheTenantDoesNotEnableIsNotOffered() async throws {
        var config = makeConfig()
        config.signInMethods = [.apple, .github]
        let client = try makeClient(transport: ScriptedTransport([connectorList]), config: config)

        let options = try await client.signInOptions()

        XCTAssertEqual(options, [.social(apple)], "GitHub is declared but not enabled for the tenant")
    }

    func testProviderFamiliesMapToMethods() {
        XCTAssertEqual(GGIDSignInMethod(provider: GGIDSocialProvider(provider: "apple-vc")), .apple)
        XCTAssertEqual(GGIDSignInMethod(provider: GGIDSocialProvider(provider: "Google")), .google)
        XCTAssertEqual(GGIDSignInMethod(provider: GGIDSocialProvider(provider: "okta")), .enterprise)
    }
}
