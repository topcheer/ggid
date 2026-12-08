import Foundation
import XCTest
@testable import GGIDClient

/// Live end-to-end run against a real deployment. Skipped unless configured:
///
///     GGID_E2E_ISSUER=https://auth-test.ggcode.dev \
///     GGID_E2E_CLIENT_ID=gcid_… GGID_E2E_TENANT_ID=… \
///     GGID_E2E_REDIRECT_URI=com.example.app:/callback   # only for the code flow \
///     GGID_E2E_FLOW=authorizationCode|passwordGrant \
///     GGID_E2E_USERNAME=… GGID_E2E_PASSWORD=… \
///     swift test --filter GGIDClientE2E
///
/// Never run this against production with a real user's password.
final class EndToEndTests: XCTestCase {
    private struct Environment {
        let values: [String: String]

        func string(_ key: String) -> String? {
            let value = values[key]?.trimmingCharacters(in: .whitespacesAndNewlines)
            return (value?.isEmpty ?? true) ? nil : value
        }
    }

    private var environment: Environment {
        Environment(values: ProcessInfo.processInfo.environment)
    }

    /// Client configuration plus the test account, or a skip.
    private func configure() throws -> (GGIDConfig, String, String) {
        let env = environment
        guard let issuerText = env.string("GGID_E2E_ISSUER"), let issuer = URL(string: issuerText),
              let clientID = env.string("GGID_E2E_CLIENT_ID"),
              let tenantID = env.string("GGID_E2E_TENANT_ID"),
              let username = env.string("GGID_E2E_USERNAME"),
              let password = env.string("GGID_E2E_PASSWORD")
        else {
            throw XCTSkip("GGID_E2E_* not set; skipping live end-to-end test")
        }
        let flowName = env.string("GGID_E2E_FLOW") ?? "authorizationCode"
        let flow: SignInFlow
        switch flowName {
        case "passwordGrant":
            flow = .passwordGrant
        case "authorizationCode":
            guard let redirect = env.string("GGID_E2E_REDIRECT_URI") else {
                throw XCTSkip("GGID_E2E_REDIRECT_URI not set for the authorizationCode flow")
            }
            flow = .authorizationCode(redirectURI: redirect)
        default:
            throw XCTSkip("unknown GGID_E2E_FLOW \(flowName)")
        }
        return (GGIDConfig(issuer: issuer, clientID: clientID, tenantID: tenantID, flow: flow), username, password)
    }

    /// Sign in, completing MFA and a first-time consent when the account needs them.
    private func signIn(_ client: GGIDClient, username: String, password: String) async throws -> Session {
        var result = try await client.signIn(username: username, password: password)
        if case .mfaRequired(let challenge) = result {
            guard let code = environment.string("GGID_E2E_MFA_CODE") else {
                throw XCTSkip("account needs MFA and GGID_E2E_MFA_CODE is not set")
            }
            result = try await client.verifyMFA(challenge, code: code)
        }
        // A freshly registered account has never authorized this client, so the
        // authorize step answers consent_required; approve it through the SDK.
        if case .consentRequired(let consent) = result {
            print("E2E consent required (first authorization of this client); approving")
            result = .signedIn(try await client.approveConsent(consent))
        }
        guard case .signedIn(let session) = result else {
            throw XCTSkip("sign-in did not complete: \(result)")
        }
        return session
    }

    /// Sends a request straight through URLSession, bypassing the SDK.
    private func raw(_ request: URLRequest) async throws -> (status: Int, body: String) {
        let (data, response) = try await URLSession.shared.data(for: request)
        return ((response as? HTTPURLResponse)?.statusCode ?? 0, String(data: data, encoding: .utf8) ?? "")
    }

    /// A refresh-token grant with a given token.
    private func rawRefresh(_ config: GGIDConfig, token: String) async throws -> (status: Int, body: String) {
        var request = URLRequest(url: config.endpoints.token)
        request.httpMethod = "POST"
        request.setValue("application/x-www-form-urlencoded", forHTTPHeaderField: "Content-Type")
        request.setValue(config.tenantID, forHTTPHeaderField: "X-Tenant-ID")
        request.httpBody = Data("grant_type=refresh_token&refresh_token=\(token)&client_id=\(config.clientID)".utf8)
        return try await raw(request)
    }

    /// `POST /oauth/revoke` exactly as ``GGIDClient/signOut()`` sends it.
    private func rawRevoke(_ config: GGIDConfig, token: String) async throws -> (status: Int, body: String) {
        var request = URLRequest(url: config.endpoints.revoke)
        request.httpMethod = "POST"
        request.setValue("application/x-www-form-urlencoded", forHTTPHeaderField: "Content-Type")
        request.setValue(config.tenantID, forHTTPHeaderField: "X-Tenant-ID")
        request.httpBody = Data("token=\(token)&token_type_hint=refresh_token&client_id=\(config.clientID)".utf8)
        return try await raw(request)
    }

    /// A token-endpoint body without its secrets: the OAuth error, or the
    /// field names - never the tokens themselves.
    private func summarizeTokenBody(_ body: String) -> String {
        guard let data = body.data(using: .utf8),
              let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        else { return body.isEmpty ? "(empty)" : String(body.prefix(120)) }
        if let error = object["error"] {
            if let text = error as? String {
                return "\(text) \(object["error_description"] as? String ?? "")".trimmingCharacters(in: .whitespaces)
            }
            if let data = try? JSONSerialization.data(withJSONObject: error, options: [.sortedKeys]),
               let text = String(data: data, encoding: .utf8) {
                return text
            }
        }
        return "fields: " + object.keys.sorted().joined(separator: ", ")
    }

    private func refreshToken(inBody body: String) -> String? {
        guard let data = body.data(using: .utf8),
              let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        else { return nil }
        return object["refresh_token"] as? String
    }

    /// The full lifecycle: sign in, profile, refresh, sign out, prove the
    /// refresh token is dead.
    func testSignInRefreshProfileSignOut() async throws {
        let (config, username, password) = try configure()
        let client = try GGIDClient(config: config, sessionStore: InMemorySessionStore())

        // 1. Sign in.
        let session = try await signIn(client, username: username, password: password)
        XCTAssertFalse(session.accessToken.isEmpty)
        XCTAssertNotNil(session.refreshToken, "offline_access must yield a refresh token")
        print("E2E sign-in ok: flow=\(config.flow) access token \(session.accessToken.count) chars, expires in \(Int(session.expiresAt.timeIntervalSinceNow))s, id token: \(session.idToken != nil)")

        // 2. Profile with the access token.
        let profile = try await client.userProfile()
        XCTAssertFalse(profile.subject.isEmpty)
        print("E2E profile ok: sub=\(profile.subject) email=\(profile.email ?? "-") tenant=\(profile.tenantID ?? "-")")

        // 3. Refresh: must be a real token request even though the session is fresh.
        let refreshed = try await client.refresh()
        XCTAssertFalse(refreshed.accessToken.isEmpty)
        XCTAssertEqual(client.currentSession(), refreshed)
        print("E2E refresh ok: rotated refresh token=\(refreshed.refreshToken != session.refreshToken)")

        // 4. Sign out. The report is the deployment's honest answer: on a
        // server whose /oauth/revoke gate does not recognise OAuth-issued
        // refresh tokens it says `refresh revoked=false`.
        let report = await client.signOut()
        print("E2E sign-out: access revoked=\(report.accessTokenRevoked) refresh revoked=\(report.refreshTokenRevoked)")
        XCTAssertNil(client.currentSession())
        XCTAssertTrue(report.refreshTokenRevoked, "the deployment did not revoke the refresh token at /oauth/revoke")

        // 5. The refresh token must be dead. When it is not, show what
        //    /oauth/revoke answers for a live token - never the tokens.
        let replay = try await rawRefresh(config, token: refreshed.refreshToken ?? "")
        print("E2E replay of signed-out refresh token: HTTP \(replay.status) \(summarizeTokenBody(replay.body))")
        if replay.status == 200, let successor = refreshToken(inBody: replay.body) {
            let revoke = try await rawRevoke(config, token: successor)
            print("E2E raw POST /oauth/revoke with a live refresh token: HTTP \(revoke.status) \(summarizeTokenBody(revoke.body))")
        }
        XCTAssertEqual(replay.status, 400, "a signed-out refresh token must be refused: the deployment did not revoke it at /oauth/revoke")
    }

    /// A rotated refresh token must stop working immediately.
    func testRotatedRefreshTokenIsRejected() async throws {
        let (config, username, password) = try configure()
        let client = try GGIDClient(config: config, sessionStore: InMemorySessionStore())
        let session = try await signIn(client, username: username, password: password)
        let old = try XCTUnwrap(session.refreshToken)
        _ = try await client.refresh()

        let replay = try await rawRefresh(config, token: old)
        print("E2E replay of rotated refresh token: HTTP \(replay.status) \(replay.body)")
        XCTAssertEqual(replay.status, 400, "a rotated refresh token must be refused")
        await client.signOut()
    }

    /// Creating a throwaway account through the SDK (and never logging in as it).
    func testSignUpCreatesAccount() async throws {
        let (config, _, _) = try configure()
        guard environment.string("GGID_E2E_ALLOW_SIGNUP") != nil else {
            throw XCTSkip("set GGID_E2E_ALLOW_SIGNUP=1 to create a throwaway account on the target deployment")
        }
        let client = try GGIDClient(config: config, sessionStore: InMemorySessionStore())
        let stamp = Int(Date().timeIntervalSince1970)
        // Random per run; it only has to satisfy the server's complexity
        // rules (8-64 characters with an upper-case letter, a lower-case
        // letter and a digit).
        var generator = SystemRandomNumberGenerator()
        let upper = Array("ABCDEFGHJKLMNPQRSTUVWXYZ")
        let lower = Array("abcdefghjkmnpqrstuvwxyz")
        let digits = Array("23456789")
        var chars: [Character] = [
            upper[Int.random(in: 0..<upper.count, using: &generator)],
            lower[Int.random(in: 0..<lower.count, using: &generator)],
            digits[Int.random(in: 0..<digits.count, using: &generator)],
        ]
        chars += (0..<17).map { _ in lower[Int.random(in: 0..<lower.count, using: &generator)] }
        let generatedPhrase = String(chars)
        do {
            let userID = try await client.signUp(
                username: "swift-e2e-\(stamp)",
                email: "swift-e2e-\(stamp)@example.test",
                password: generatedPhrase
            )
            print("E2E sign-up ok: user_id=\(userID)")
        } catch GGIDError.registrationDisabled {
            print("E2E sign-up: registration is disabled for this tenant (expected on some deployments)")
        }
    }
}
