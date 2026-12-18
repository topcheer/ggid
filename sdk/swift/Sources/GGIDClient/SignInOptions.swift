import Foundation

/// A sign-in method an app can offer. Declare the ones your app renders in
/// ``GGIDConfig/signInMethods``; ``GGIDClient/signInOptions()`` then returns
/// only those.
public enum GGIDSignInMethod: String, Sendable, Hashable, CaseIterable {
    /// Username or email and password (``GGIDClient/signIn(username:password:)``),
    /// and with it self-service registration.
    case password
    case apple
    case google
    case microsoft
    case github
    case gitlab
    /// A tenant's own SSO connector, and any connector of a family this SDK
    /// does not name.
    case enterprise

    /// The method that admits the connectors of a provider family.
    public init(provider: GGIDSocialProvider) {
        switch provider {
        case .apple: self = .apple
        case .google: self = .google
        case .microsoft: self = .microsoft
        case .github: self = .github
        case .gitlab: self = .gitlab
        case .enterprise: self = .enterprise
        }
    }
}

/// A sign-in option: what the app renders on its sign-in screen.
public enum GGIDSignInOption: Sendable, Hashable {
    /// Username or email and password.
    case password
    /// A connector the tenant enabled: ``GGIDClient/signIn(with:)`` opens its
    /// page, and for Apple ``GGIDClient/signInWithApple(presentationAnchor:)``
    /// the platform's sheet.
    case social(GGIDSocialConnector)
}

public extension GGIDClient {
    /// The sign-in options this app can offer right now: the tenant's enabled
    /// connectors, kept to the methods the app declared in
    /// ``GGIDConfig/signInMethods`` and to what this platform can run. Render
    /// these and nothing else, so an option appears only when both the app
    /// and the tenant offer it.
    ///
    /// `.password` is listed when the app declares it, or declares nothing.
    /// Whether the tenant accepts a password for a given account is for the
    /// sign-in to answer.
    func signInOptions() async throws -> [GGIDSignInOption] {
        let connectors = try await socialConnectors()
        let declared = Set(config.signInMethods)
        var options: [GGIDSignInOption] = []
        if declared.isEmpty || declared.contains(.password) {
            options.append(.password)
        }
        for connector in connectors where connector.kind.isAvailable {
            if declared.isEmpty || declared.contains(GGIDSignInMethod(provider: connector.kind)) {
                options.append(.social(connector))
            }
        }
        return options
    }
}
