import Foundation
import GGIDClient

// A scripted GGID deployment for the demo: every endpoint answers like the
// real one, so each screen (sign-in, MFA, locked account, consent, sign-up,
// social sign-in, profile) can be shown without a server.
//
// Username chooses the path:  "mfa" -> second factor, "consent" -> consent
// screen, "change" -> password change required, "locked" -> locked account,
// anything else -> straight in. Any password is accepted.

enum DemoServer {
    static let redirectURI = "virtualcourt://oauth/callback"

    static func client() -> GGIDClient {
        var config = GGIDConfig(
            issuer: URL(string: "https://auth.demo.invalid")!,
            clientID: "gcid_virtualcourt",
            tenantID: "11111111-1111-1111-1111-111111111111",
            flow: .authorizationCode(redirectURI: "com.virtualcourt.app:/oauth/callback"),
            socialRedirectURI: redirectURI
        )
        config.automaticallyApproveConsent = false
        return try! GGIDClient(config: config, sessionStore: InMemorySessionStore(), transport: DemoTransport())
    }

    /// A fake JWT whose `exp` is `minutes` from now.
    static func token(minutes: Int = 60, subject: String = "u-ada") -> String {
        let header = Data(#"{"alg":"RS256"}"#.utf8).base64URLEncoded()
        let payload = Data(#"{"sub":"\#(subject)","exp":\#(Int(Date().addingTimeInterval(TimeInterval(minutes * 60)).timeIntervalSince1970))}"#.utf8).base64URLEncoded()
        return "\(header).\(payload).c2ln"
    }
}

private extension Data {
    func base64URLEncoded() -> String {
        base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }
}

final class DemoTransport: HTTPTransport, @unchecked Sendable {
    private let lock = NSLock()
    private var consentShown = false

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        try await Task.sleep(for: .milliseconds(180))
        return lock.withLock { respond(request) }
    }

    private func respond(_ request: HTTPRequest) -> HTTPResponse {
        let query = URLComponents(url: request.url, resolvingAgainstBaseURL: false)?.queryItems ?? []
        func value(_ name: String) -> String? { query.first { $0.name == name }?.value }
        let body = request.body.flatMap { try? JSONSerialization.jsonObject(with: $0) } as? [String: Any] ?? [:]

        switch (request.method, request.url.path) {
        case ("GET", "/api/v1/auth/social/connectors"):
            return json([
                ["id": "apple", "name": "Apple", "provider": "apple"],
                ["id": "google", "name": "Google", "provider": "google"],
                ["id": "microsoft", "name": "Microsoft", "provider": "microsoft"],
                ["id": "github", "name": "GitHub", "provider": "github"],
                ["id": "c-okta", "name": "Acme Okta", "provider": "okta"],
            ])
        case ("POST", "/api/v1/auth/verify"):
            let username = (body["username"] as? String ?? "").lowercased()
            let hasCode = (body["mfa_code"] as? String)?.isEmpty == false
            if hasCode { return json(["auth_ticket": "ticket-\(username)"]) }
            switch username {
            case "mfa":
                return json(["error": ["code": "mfa_required", "message": "mfa required"]], status: 403)
            case "consent":
                return json(["auth_ticket": "ticket-consent"])
            case "change":
                return json(["must_change_password": true, "user_id": "u-change"])
            case "locked":
                return json(["error": ["code": "account_locked", "message": "locked"], "retry_after": 120], status: 423)
            default:
                return json(["auth_ticket": "ticket-\(username)"])
            }
        case ("GET", "/oauth/authorize"):
            let state = value("state") ?? ""
            let consent = (value("auth_ticket") == "ticket-consent") && !consentShown
            if consent {
                consentShown = true
                return json([
                    "status": "consent_required",
                    "consent_url": "/oauth/consent?ticket=ticket-consent&state=\(state)",
                    "client_id": "gcid_virtualcourt",
                    "client_name": "VirtualCourt",
                    "requested_scopes": ["openid", "profile", "email", "offline_access", "hearings:read"],
                    "state": state,
                ])
            }
            return HTTPResponse(status: 302, headers: ["Location": "com.virtualcourt.app:/oauth/callback?code=code-1&state=\(state)"], body: Data())
        case ("GET", "/oauth/consent"):
            let state = value("state") ?? ""
            return HTTPResponse(status: 302, headers: ["Location": "com.virtualcourt.app:/oauth/callback?code=code-2&state=\(state)"], body: Data())
        case ("POST", "/oauth/token"):
            return json(["access_token": token(), "token_type": "Bearer", "expires_in": 3600, "refresh_token": "refresh-demo", "id_token": token(subject: "u-ada")])
        case ("GET", "/api/v1/oauth/userinfo"):
            return json([
                "sub": "u-ada", "name": "Ada Lovelace", "preferred_username": "ada",
                "email": "ada@virtualcourt.example", "email_verified": true,
                "tenant_id": "11111111-1111-1111-1111-111111111111",
            ])
        case ("GET", "/api/v1/auth/me"):
            return json([
                "user_id": "u-social", "username": "counsel", "email": "counsel@virtualcourt.example",
                "tenant_id": "11111111-1111-1111-1111-111111111111", "roles": ["viewer"],
            ])
        case ("POST", "/api/v1/auth/register"):
            if (body["username"] as? String) == "taken" {
                return json(["error": ["code": "already_exists", "message": "exists"]], status: 409)
            }
            return json(["user_id": "u-new"], status: 201)
        case ("POST", "/oauth/revoke"):
            return json(["status": "token revoked"])
        default:
            return json(["error": ["code": "not_found", "message": "demo has no \(request.method) \(request.url.path)"]], status: 404)
        }
    }

    private func json(_ object: Any, status: Int = 200) -> HTTPResponse {
        HTTPResponse(status: status, headers: ["Content-Type": "application/json"], body: try! JSONSerialization.data(withJSONObject: object))
    }

    private func token(subject: String = "u-ada") -> String {
        DemoServer.token(subject: subject)
    }
}

/// The provider page in demo mode: a short pause, then the callback the auth
/// service would redirect to. `mfa` as username and "cancel" as provider
/// path part make it fail, to show the error banners.
struct DemoWebAuthenticationSession: GGIDWebAuthenticationSession {
    func start(_ url: URL, callbackURLScheme: String) async throws -> URL {
        try await Task.sleep(for: .milliseconds(700))
        let provider = url.lastPathComponent
        let token = DemoServer.token(subject: "u-social").replacingOccurrences(of: "+", with: "%2B")
        return URL(string: "\(DemoServer.redirectURI)#access_token=\(token)&token_type=Bearer&provider=\(provider)")!
    }
}

/// Live deployment from the `GGID_E2E_*` variables (same names as the e2e
/// tests); `nil` when they are not set.
enum LiveDeployment {
    static func client() -> GGIDClient? {
        let env = ProcessInfo.processInfo.environment
        guard let issuerRaw = env["GGID_E2E_ISSUER"], let issuer = URL(string: issuerRaw),
              let clientID = env["GGID_E2E_CLIENT_ID"], let tenantID = env["GGID_E2E_TENANT_ID"]
        else { return nil }
        let flow: SignInFlow = env["GGID_E2E_FLOW"] == "password"
            ? .passwordGrant
            : .authorizationCode(redirectURI: env["GGID_E2E_REDIRECT_URI"] ?? "com.virtualcourt.app:/oauth/callback")
        return try? GGIDClient(
            config: GGIDConfig(issuer: issuer, clientID: clientID, tenantID: tenantID, flow: flow,
                               socialRedirectURI: env["GGID_E2E_SOCIAL_REDIRECT_URI"]),
            sessionStore: InMemorySessionStore()
        )
    }
}
