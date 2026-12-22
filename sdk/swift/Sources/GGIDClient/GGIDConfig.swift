import Foundation

/// How ``GGIDClient/signIn(username:password:)`` turns credentials into a
/// session. Both flows are plain HTTPS requests from the app: neither opens a
/// browser, a web view or an authentication session.
public enum SignInFlow: Sendable, Equatable {
    /// Browser-less form of the hosted login page. The client verifies the
    /// credentials (`POST /api/v1/auth/verify`), receives a one-time
    /// `auth_ticket`, calls the authorization endpoint without following its
    /// 302 and exchanges the code with PKCE.
    ///
    /// `redirectURI` must be registered for the client; it is never opened -
    /// the SDK only reads the code out of the `Location` header - so it does
    /// not need a custom URL scheme. Yields an ID token.
    case authorizationCode(redirectURI: String)

    /// OAuth 2.0 resource-owner password grant (`POST /oauth/token`,
    /// `grant_type=password`). One round trip, supports backup codes, but the
    /// client must be registered with the `password` grant type and no ID
    /// token is issued.
    case passwordGrant
}

/// Client configuration.
public struct GGIDConfig: Sendable, Equatable {
    /// Endpoint URLs. The defaults are derived from `issuer`; override them
    /// only for a deployment that splits its services across host names.
    public struct Endpoints: Sendable, Equatable {
        public var authorize: URL
        public var token: URL
        public var revoke: URL
        public var verify: URL
        public var register: URL
        public var userinfo: URL

        public init(authorize: URL, token: URL, revoke: URL, verify: URL, register: URL, userinfo: URL) {
            self.authorize = authorize
            self.token = token
            self.revoke = revoke
            self.verify = verify
            self.register = register
            self.userinfo = userinfo
        }

        /// `GET /api/v1/oauth/userinfo` is the profile endpoint that accepts
        /// client-audience access tokens. The discovery document advertises
        /// `/oauth/userinfo`, which the gateway only opens to tokens minted
        /// for the gateway's own audience.
        public static func standard(for issuer: URL) -> Endpoints {
            Endpoints(
                authorize: issuer.appendingPathComponent("oauth/authorize"),
                token: issuer.appendingPathComponent("oauth/token"),
                revoke: issuer.appendingPathComponent("oauth/revoke"),
                verify: issuer.appendingPathComponent("api/v1/auth/verify"),
                register: issuer.appendingPathComponent("api/v1/auth/register"),
                userinfo: issuer.appendingPathComponent("api/v1/oauth/userinfo")
            )
        }
    }

    /// Issuer of the production deployment.
    public static let productionIssuer = URL(string: "https://auth.ggid.dev")!

    /// Default scopes for a native app session: profile plus a refresh token.
    public static let defaultScopes = ["openid", "profile", "email", "offline_access"]

    public let issuer: URL
    public let clientID: String
    public let tenantID: String
    public var scopes: [String]
    public var flow: SignInFlow
    public var endpoints: Endpoints
    /// `Accept-Language` for server-side messages (default `"en"`).
    public var locale: String?
    /// Follow the `consent_url` returned for extended scopes instead of
    /// surfacing ``SignInResult/consentRequired(_:)`` to the app.
    public var automaticallyApproveConsent: Bool
    /// Deep link the browser comes back to once a social / federated sign-in
    /// completes, e.g. `"virtualcourt://oauth/callback"`. Setting it switches
    /// on the connector buttons ("Continue with Apple", ...) of the UI kit;
    /// leave it `nil` when the app only signs in with credentials.
    ///
    /// Two things have to match: the URI is registered for the client, like
    /// the redirect URI of the authorization-code flow (the service checks
    /// that before it issues the code), and the app registers its scheme as a
    /// URL type so the system routes the callback home.
    public var socialRedirectURI: String? {
        didSet { socialRedirectURI = socialRedirectURI?.trimmingCharacters(in: .whitespacesAndNewlines) }
    }
    /// How ``GGIDClient/signInWithApple(presentationAnchor:)`` signs in. The
    /// default is the platform's own sheet, with the provider's page in the
    /// browser sheet wherever the first cannot run.
    public var appleSignInMode: GGIDAppleSignInMode
    /// The sign-in methods this app offers. Empty - the default - admits every
    /// method the tenant enables. List the ones the app renders (for example
    /// `[.apple]` for an app that offers nothing else) and
    /// ``GGIDClient/signInOptions()`` returns only those.
    public var signInMethods: [GGIDSignInMethod]

    public init(
        issuer: URL,
        clientID: String,
        tenantID: String,
        scopes: [String] = GGIDConfig.defaultScopes,
        flow: SignInFlow,
        endpoints: Endpoints? = nil,
        locale: String? = "en",
        automaticallyApproveConsent: Bool = false,
        socialRedirectURI: String? = nil,
        appleSignInMode: GGIDAppleSignInMode = .nativeWithWebFallback,
        signInMethods: [GGIDSignInMethod] = []
    ) {
        self.issuer = issuer
        self.clientID = clientID
        self.tenantID = tenantID
        self.scopes = scopes
        self.flow = flow
        self.endpoints = endpoints ?? .standard(for: issuer)
        self.locale = locale
        self.automaticallyApproveConsent = automaticallyApproveConsent
        self.socialRedirectURI = socialRedirectURI?.nonEmpty
        self.appleSignInMode = appleSignInMode
        self.signInMethods = signInMethods
    }

    /// Configuration for the production issuer.
    public static func production(
        clientID: String,
        tenantID: String,
        flow: SignInFlow,
        scopes: [String] = GGIDConfig.defaultScopes,
        socialRedirectURI: String? = nil
    ) -> GGIDConfig {
        GGIDConfig(issuer: productionIssuer, clientID: clientID, tenantID: tenantID, scopes: scopes, flow: flow,
                   socialRedirectURI: socialRedirectURI)
    }

    public var scopeString: String {
        scopes.joined(separator: " ")
    }

    /// Scheme of ``socialRedirectURI`` - what the browser sheet waits for.
    public var socialRedirectScheme: String? {
        socialRedirectURI.flatMap { URLComponents(string: $0)?.scheme?.nonEmpty }
    }

    /// `GET /api/v1/auth/social/connectors`: the tenant's enabled connectors.
    public var socialConnectorsURL: URL {
        issuer.appendingPathComponent("api/v1/auth/social/connectors")
    }

    /// `GET /api/v1/auth/social/{provider}`: 302 to the provider's page.
    public var socialAuthorizeURL: URL {
        issuer.appendingPathComponent("api/v1/auth/social")
    }

    /// `GET /api/v1/auth/me`: profile for tokens minted by a social sign-in.
    public var authMeURL: URL {
        issuer.appendingPathComponent("api/v1/auth/me")
    }

    /// `POST /api/v1/auth/social/apple/native`: Sign in with Apple from the
    /// platform's own sheet. The app posts the code the sheet returned.
    public var appleNativeSignInURL: URL {
        issuer.appendingPathComponent("api/v1/auth/social/apple/native")
    }

    /// `POST /api/v1/auth/social/provision`: the account choice of a first
    /// social sign-in - a new account, an existing one to bind to, or the
    /// anonymous account the app already signed the person in with.
    public var socialProvisionURL: URL {
        issuer.appendingPathComponent("api/v1/auth/social/provision")
    }

    /// `POST /api/v1/auth/account/delete`: the signed-in user deletes their
    /// own account after proving they own it.
    public var accountDeleteURL: URL {
        issuer.appendingPathComponent("api/v1/auth/account/delete")
    }

    var redirectURI: String? {
        if case .authorizationCode(let uri) = flow { uri }
        else { nil }
    }

    /// Problems that make the client unusable, for ``GGIDClient/init(config:sessionStore:transport:)``.
    func validate() -> [String] {
        var problems: [String] = []
        if clientID.nonEmpty == nil { problems.append("clientID is empty") }
        if tenantID.nonEmpty == nil { problems.append("tenantID is empty") }
        if scopes.isEmpty || scopes.contains(where: { $0.nonEmpty == nil || $0.contains(where: { $0.isWhitespace }) }) {
            problems.append("scopes must be non-empty space-free tokens")
        }
        let scheme = issuer.scheme?.lowercased() ?? ""
        if scheme != "https" {
            let local = ["localhost", "127.0.0.1", "::1", "[::1]"].contains(issuer.host ?? "")
            if scheme != "http" || !local {
                problems.append("issuer must use https (http is allowed for localhost only)")
            }
        }
        if issuer.query != nil || issuer.fragment != nil {
            problems.append("issuer must not contain a query or fragment")
        }
        if case .authorizationCode(let uri) = flow {
            let trimmed = uri.nonEmpty
            if trimmed == nil || !(trimmed ?? "").allSatisfy({ !$0.isWhitespace }) {
                problems.append("the authorizationCode flow needs a redirect URI without whitespace")
            }
        }
        if let social = socialRedirectURI {
            let parsedScheme = URLComponents(string: social)?.scheme
            if parsedScheme == nil || (parsedScheme ?? "").isEmpty || social.contains(where: { $0.isWhitespace }) {
                problems.append("socialRedirectURI must be a URL with a scheme and no whitespace")
            } else if social.contains("#") {
                problems.append("socialRedirectURI must not contain a fragment (the callback code arrives in the query)")
            }
        }
        return problems
    }
}
