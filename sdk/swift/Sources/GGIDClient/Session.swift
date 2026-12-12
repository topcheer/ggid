import Foundation

/// An authenticated end-user session: the tokens and when the access token
/// expires. `Codable` so a ``SessionStoring`` can persist it.
public struct Session: Codable, Sendable, Equatable {
    /// Seconds before expiry at which ``GGIDClient/validSession()`` refreshes
    /// preemptively: the access token's, and the ID token's when it has one.
    public static let refreshSkew: TimeInterval = 60

    public let accessToken: String
    /// Present when the session was created with the `offline_access` scope.
    public let refreshToken: String?
    /// Present in the `authorizationCode` flow (and whenever the server issued one).
    public let idToken: String?
    public let expiresAt: Date
    public let scope: String?
    public let clientID: String
    public let tenantID: String
    /// Provider slug (`"apple"`, `"google"`, ...) when a social / federated
    /// connector signed the person in; `nil` when none was involved (a
    /// password, passkey or plain OAuth sign-in). A connector sign-in that
    /// went through the code flow - the connector's page in the browser
    /// sheet, or the platform's "Sign in with Apple" sheet - is made like
    /// any other code sign-in, so the session carries a refresh token with
    /// `offline_access`. Only a session made from the legacy form callback
    /// carries an auth-service token and no refresh token: it lasts until
    /// `expiresAt`, and the person signs in again afterwards.
    public let signInProvider: String?

    public init(
        accessToken: String,
        refreshToken: String?,
        idToken: String?,
        expiresAt: Date,
        scope: String?,
        clientID: String,
        tenantID: String,
        signInProvider: String? = nil
    ) {
        self.accessToken = accessToken
        self.refreshToken = refreshToken
        self.idToken = idToken
        self.expiresAt = expiresAt
        self.scope = scope
        self.clientID = clientID
        self.tenantID = tenantID
        self.signInProvider = signInProvider
    }

    public var isExpired: Bool {
        isExpired(at: Date())
    }

    public func isExpired(at now: Date) -> Bool {
        now >= expiresAt
    }

    /// True inside the refresh window (within `window` seconds of expiry).
    public func isExpiring(within window: TimeInterval = Session.refreshSkew, now: Date = Date()) -> Bool {
        now.addingTimeInterval(window) >= expiresAt
    }

    /// True when the ID token's own `exp` has passed. `false` when the session
    /// has no ID token, or its `exp` cannot be read.
    public var isIDTokenExpired: Bool {
        isIDTokenExpiring(within: 0)
    }

    /// True inside the refresh window for the ID token's own `exp` (within
    /// `window` seconds of it). `false` without an ID token, so that the
    /// access token's `expiresAt` decides alone.
    ///
    /// The server gives the ID token a lifetime of its own, so it can expire
    /// while the access token is still valid; a relying party that validates
    /// it would then refuse the session. ``GGIDClient/validSession()``
    /// refreshes inside this window as well.
    public func isIDTokenExpiring(within window: TimeInterval = Session.refreshSkew, now: Date = Date()) -> Bool {
        guard let idTokenExpiresAt = idTokenClaims?.expiresAt else { return false }
        return now.addingTimeInterval(window) >= idTokenExpiresAt
    }

    /// Claims of the ID token. The signature is NOT verified here: the token
    /// arrived over TLS straight from the token endpoint, and the caller can
    /// check `nonce` via ``GGIDClient`` (which binds it to the sign-in).
    /// Values are used for display only; never for authorization decisions.
    public var idTokenClaims: IDTokenClaims? {
        idToken.flatMap(IDTokenClaims.decode)
    }
}

/// Claims read from an ID token payload (see ``Session/idTokenClaims``).
public struct IDTokenClaims: Sendable, Equatable {
    public let subject: String
    public let issuer: String?
    public let audience: [String]
    public let name: String?
    public let email: String?
    public let emailVerified: Bool?
    public let tenantID: String?
    public let nonce: String?
    public let issuedAt: Date?
    public let expiresAt: Date?

    static func decode(from idToken: String) -> IDTokenClaims? {
        let parts = idToken.split(separator: ".").map(String.init)
        guard parts.count >= 2,
              let payload = PKCE.base64URLDecode(parts[1]),
              let json = (try? JSONSerialization.jsonObject(with: payload)) as? [String: Any],
              let subject = json["sub"] as? String
        else { return nil }
        let audience: [String]
        if let list = json["aud"] as? [String] {
            audience = list
        } else if let single = json["aud"] as? String {
            audience = [single]
        } else {
            audience = []
        }
        return IDTokenClaims(
            subject: subject,
            issuer: json["iss"] as? String,
            audience: audience,
            name: json["name"] as? String,
            email: json["email"] as? String,
            emailVerified: JSONValue.bool(json, "email_verified"),
            tenantID: (json["tenant_id"] as? String) ?? (json["tid"] as? String),
            nonce: json["nonce"] as? String,
            issuedAt: JSONValue.int(json, "iat").map { Date(timeIntervalSince1970: TimeInterval($0)) },
            expiresAt: JSONValue.int(json, "exp").map { Date(timeIntervalSince1970: TimeInterval($0)) }
        )
    }
}

/// Profile of the signed-in user, as returned by the userinfo endpoint.
public struct UserProfile: Sendable, Equatable {
    public let subject: String
    public let name: String?
    public let email: String?
    public let emailVerified: Bool?
    public let preferredUsername: String?
    public let tenantID: String?

    public init(
        subject: String,
        name: String? = nil,
        email: String? = nil,
        emailVerified: Bool? = nil,
        preferredUsername: String? = nil,
        tenantID: String? = nil
    ) {
        self.subject = subject
        self.name = name
        self.email = email
        self.emailVerified = emailVerified
        self.preferredUsername = preferredUsername
        self.tenantID = tenantID
    }

    init?(json: [String: Any]) {
        guard let subject = json["sub"] as? String else { return nil }
        self.init(
            subject: subject,
            name: json["name"] as? String,
            email: json["email"] as? String,
            emailVerified: JSONValue.bool(json, "email_verified") ?? (json["email_verified"] as? String).flatMap { $0 == "true" ? true : ($0 == "false" ? false : nil) },
            preferredUsername: json["preferred_username"] as? String,
            tenantID: (json["tenant_id"] as? String) ?? (json["tid"] as? String)
        )
    }
}
