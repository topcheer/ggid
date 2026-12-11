import Foundation
import XCTest
@testable import GGIDClient

/// Live end-to-end run of Sign in with Apple from the system sheet, with the
/// sheet alone replaced by a scripted one. Skipped unless configured, like
/// `EndToEndTests`:
///
///     GGID_E2E_ISSUER=http://127.0.0.1:18080 \
///     GGID_E2E_CLIENT_ID=gcid_… GGID_E2E_TENANT_ID=… \
///     GGID_E2E_APPLE_REDIRECT_URI=app.example:/oauth/callback   # registered for the client
///     GGID_E2E_APPLE_CODE=<code the platform's sheet returned>  # for the sign-in itself
///     GGID_E2E_APPLE_EXPECT=known|choice                         # what the service answers first
///     GGID_E2E_APPLE_DELETE_CODE=<a second code>                # delete the account afterwards
///     GGID_E2E_APPLE_AGAIN_CODE=<a third code>                 # ...and sign up again after the deletion
///     swift test --filter GGIDClientE2E
///
/// The code is good for one request and for a few minutes, so fetch it right
/// before the run. The tenant's Apple connector must name the client's App ID
/// in `native_apps`. Nothing here opens a sheet or touches the Keychain.
final class NativeAppleEndToEndTests: XCTestCase {
    private var environment: [String: String] {
        let all = ProcessInfo.processInfo.environment
        return all.reduce(into: [:]) { result, pair in
            let value = pair.value.trimmingCharacters(in: .whitespacesAndNewlines)
            result[pair.key] = value.isEmpty ? nil : value
        }
    }

    private func string(_ key: String) -> String? {
        environment[key].flatMap { $0.isEmpty ? nil : $0 }
    }

    private func config() throws -> GGIDConfig {
        guard let issuerText = string("GGID_E2E_ISSUER"), let issuer = URL(string: issuerText),
              let clientID = string("GGID_E2E_CLIENT_ID"),
              let tenantID = string("GGID_E2E_TENANT_ID"),
              let redirectURI = string("GGID_E2E_APPLE_REDIRECT_URI")
        else {
            throw XCTSkip("GGID_E2E_* not set; skipping the live native Sign in with Apple test")
        }
        return GGIDConfig(
            issuer: issuer, clientID: clientID, tenantID: tenantID,
            flow: .authorizationCode(redirectURI: "https://app.example.com/oauth/callback"),
            socialRedirectURI: redirectURI
        )
    }

    /// Stands in for the system sheet: answers with the codes it was given,
    /// one per request, in order.
    private final class Sheet: GGIDNativeAuthorizationSession, @unchecked Sendable {
        private let lock = NSLock()
        private var answers: [Result<GGIDAppleSignInCredential, any Error>]

        init(_ credentials: [GGIDAppleSignInCredential]) {
            answers = credentials.map { .success($0) }
        }

        @MainActor
        func start(presentationAnchor: GGIDPresentationAnchor?) async throws -> GGIDAppleSignInCredential {
            let answer = lock.withLock {
                answers.isEmpty ? Result<GGIDAppleSignInCredential, any Error>.failure(GGIDError.appleSignInUnavailable) : answers.removeFirst()
            }
            return try answer.get()
        }
    }

    /// A browser sheet that must never open: a fallback would be a wrong
    /// answer on a service that has the native endpoint.
    private struct NoBrowserSheet: GGIDWebAuthenticationSession {
        func start(_ url: URL, callbackURLScheme: String) async throws -> URL {
            throw GGIDError.socialSignInUnavailable
        }
    }

    private func client(config: GGIDConfig, credentials: [GGIDAppleSignInCredential], store: SessionStoring = InMemorySessionStore()) throws -> GGIDClient {
        try GGIDClient(
            config: config,
            sessionStore: store,
            transport: URLSessionTransport(),
            nativeAuthorizationSession: Sheet(credentials),
            webAuthenticationSession: NoBrowserSheet()
        )
    }

    private func client(config: GGIDConfig, credential: GGIDAppleSignInCredential, store: SessionStoring = InMemorySessionStore()) throws -> GGIDClient {
        try client(config: config, credentials: [credential], store: store)
    }

    /// The service knows the endpoint: a made-up code is refused by the
    /// provider (`invalid_code`), which is only possible when the request went
    /// all the way to the Apple client's token endpoint and back.
    func testTheServiceSpeaksTheNativeEndpoint() async throws {
        var config = try config()
        config.appleSignInMode = .nativeOnly
        let client = try client(config: config, credential: GGIDAppleSignInCredential(authorizationCode: "not-a-code-the-provider-issued"))

        let options = try await client.signInOptions()
        print("E2E: the tenant offers \(options.map(describe))")

        do {
            _ = try await client.signInWithApple()
            XCTFail("a made-up code signed in")
        } catch let error as GGIDError {
            switch error {
            case .socialSignInFailed(let code, _) where code == "invalid_code":
                print("E2E: native endpoint reached; the provider refused the made-up code (invalid_code)")
            case .socialSignInUnavailable:
                print("E2E: the service has no native sign-in for this client (native_not_enabled)")
            default:
                XCTFail("unexpected answer for a made-up code: \(error)")
            }
        }
        XCTAssertNil(client.currentSession())
    }

    /// A real code from the sheet: the sign-in runs all the way to a stored
    /// session, through whichever steps the account needs.
    func testASheetCodeSignsAllTheWay() async throws {
        guard let code = string("GGID_E2E_APPLE_CODE") else {
            throw XCTSkip("GGID_E2E_APPLE_CODE not set; skipping the sign-in itself")
        }
        let config = try config()
        let store = InMemorySessionStore()
        // With GGID_E2E_APPLE_DELETE_CODE the account is deleted afterwards
        // with a second code from the sheet: the account this sign-in makes
        // has no password. With GGID_E2E_APPLE_AGAIN_CODE too, the same Apple
        // Account signs up again after the deletion, with a third code.
        let deleteCode = string("GGID_E2E_APPLE_DELETE_CODE")
        let againCode = string("GGID_E2E_APPLE_AGAIN_CODE")
        var credentials = [GGIDAppleSignInCredential(
            authorizationCode: code,
            givenName: string("GGID_E2E_APPLE_GIVEN_NAME"),
            familyName: string("GGID_E2E_APPLE_FAMILY_NAME")
        )]
        if let deleteCode {
            credentials.append(GGIDAppleSignInCredential(authorizationCode: deleteCode))
        }
        if deleteCode != nil, let againCode {
            credentials.append(GGIDAppleSignInCredential(authorizationCode: againCode))
        }
        let client = try client(config: config, credentials: credentials, store: store)

        let (askedForChoice, outcome) = try await signInToASession(client)
        if !askedForChoice {
            print("E2E: known account")
            if string("GGID_E2E_APPLE_EXPECT") == "choice" {
                return XCTFail("expected the account choice")
            }
        }

        guard case .signedIn(let session) = outcome else {
            return XCTFail("sign-in did not complete: \(outcome)")
        }
        XCTAssertFalse(session.accessToken.isEmpty)
        XCTAssertNotNil(session.refreshToken, "a native sign-in is a code sign-in: its session refreshes")
        XCTAssertEqual(session.signInProvider, "apple")
        XCTAssertEqual(store.loadSession()?.accessToken, session.accessToken, "the session is stored")

        let profile = try await client.userProfile()
        print("E2E: signed in as \(profile.subject) (\(profile.preferredUsername ?? "no username"), \(profile.email ?? "no address"))")
        if deleteCode != nil {
            // Requirement of the app stores: an account without a password is
            // deleted by proving ownership with the sheet once more.
            try await client.deleteAccount()
            XCTAssertNil(client.currentSession(), "the session of a deleted account is gone")
            print("E2E: account deleted with a second code from the sheet")
            if againCode != nil {
                // The deletion gave up the account's address and name with it, so
                // the same Apple Account signs up again as it did the first time
                // and makes a NEW account. (While the deleted account kept its
                // address, create answered `emailTaken`.)
                let (askedAgain, again) = try await signInToASession(client)
                XCTAssertTrue(askedAgain, "after the deletion the service asks for the account choice again")
                guard case .signedIn(let newSession) = again else {
                    return XCTFail("sign-up after the deletion did not complete: \(again)")
                }
                let newProfile = try await client.userProfile()
                XCTAssertFalse(newSession.accessToken.isEmpty)
                XCTAssertNotEqual(newProfile.subject, profile.subject, "the account made after the deletion is a new one")
                print("E2E: signed up again after the deletion, as a new account (\(newProfile.subject))")
            }
            return
        }
        let report = await client.signOut()
        print("E2E: signed out; revoked refresh=\(report.refreshTokenRevoked) access=\(report.accessTokenRevoked)")
        XCTAssertNil(client.currentSession())
    }

    /// One sign-in from the sheet to a session, through whichever steps the
    /// account needs: the account choice (create), and the consent the first
    /// time the account authorizes this client. `askedForChoice` is false for a
    /// known account, which signs straight in.
    private func signInToASession(_ client: GGIDClient) async throws -> (askedForChoice: Bool, outcome: GGIDAppleSignInOutcome) {
        var outcome = try await client.signInWithApple()
        var askedForChoice = false
        if case .accountChoiceRequired(let choice) = outcome {
            askedForChoice = true
            print("E2E: first sign-in, the service asks for the account choice (\(choice.email ?? "no address"), \(choice.name ?? "no name"))")
            outcome = try await client.resolveAccountChoice(choice, action: .create)
        }
        if case .consentRequired = outcome {
            print("E2E: consent required (first authorization of this client); approving")
            outcome = .signedIn(try await client.approveConsent(try consent(of: outcome)))
        }
        return (askedForChoice, outcome)
    }

    private func consent(of outcome: GGIDAppleSignInOutcome) throws -> GGIDClient.ConsentRequest {
        guard case .consentRequired(let consent) = outcome else {
            throw GGIDError.invalidResponse
        }
        return consent
    }

    private func describe(_ option: GGIDSignInOption) -> String {
        switch option {
        case .password: "password"
        case .social(let connector): connector.provider
        }
    }
}
