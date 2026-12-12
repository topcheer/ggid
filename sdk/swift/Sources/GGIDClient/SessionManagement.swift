import Foundation

/// Outcome of ``GGIDClient/signOut()``.
public struct SignOutReport: Sendable, Equatable {
    /// The server confirmed the access token is no longer accepted.
    public let accessTokenRevoked: Bool
    /// The server confirmed the refresh token is no longer accepted (`false`
    /// also when the session had none).
    public let refreshTokenRevoked: Bool

    public var allRevoked: Bool {
        accessTokenRevoked && refreshTokenRevoked
    }
}

extension GGIDClient {
    func loadMatchingSession() -> Session? {
        guard let session = store.loadSession(),
              session.clientID == config.clientID,
              session.tenantID == config.tenantID
        else { return nil }
        return session
    }

    /// A session with a usable access token - and a usable ID token where it
    /// has one: the stored one when both are far enough from expiry, otherwise
    /// the result of a refresh. Refreshes are serialized, so concurrent
    /// callers share one round trip.
    public func validSession() async throws -> Session {
        guard let session = loadMatchingSession() else {
            throw GGIDError.sessionExpired
        }
        if !session.isExpiring(), !session.isIDTokenExpiring() {
            return session
        }
        return try await refresh(force: false)
    }

    /// Exchange the stored refresh token for a new access token.
    /// - Throws: ``GGIDError/sessionExpired`` when the server refused the
    ///   refresh token (revoked, rotated, expired); the stored session is
    ///   cleared in that case.
    @discardableResult
    public func refresh() async throws -> Session {
        try await refresh(force: true)
    }

    /// `force == false` (preemptive path): when a refresh that ran while this
    /// caller waited already replaced the session, return that one instead of
    /// rotating the token a second time.
    func refresh(force: Bool) async throws -> Session {
        try await refreshLock.run { [self] in
            // Re-read: a refresh that ran while this caller waited may have
            // replaced the session already.
            guard let latest = loadMatchingSession() else {
                throw GGIDError.sessionExpired
            }
            if !force && !latest.isExpiring() && !latest.isIDTokenExpiring() {
                return latest
            }
            guard let refreshToken = latest.refreshToken?.nonEmpty else {
                // Without `offline_access` the session cannot be extended.
                // Nothing can mint a fresh ID token either, so a session
                // whose ID token is dead is over even if the access token
                // is not: a relying party would refuse it.
                if latest.isExpired || latest.isIDTokenExpired {
                    store.clearSession()
                    throw GGIDError.sessionExpired
                }
                return latest
            }
            var form = [
                "grant_type": "refresh_token",
                "refresh_token": refreshToken,
                "client_id": config.clientID,
            ]
            // The scopes the session was granted, named in the request. A
            // server that reads a refresh without `scope` as "no scope"
            // drops `openid` from the grant and issues no ID token, so the
            // one from the sign-in outlives its own lifetime. Asked for by
            // name the grant stays what it was; the server narrows to it.
            let scope = latest.scope?.nonEmpty ?? config.scopeString
            if !scope.isEmpty {
                form["scope"] = scope
            }
            let response = try await api.postForm(
                config.endpoints.token,
                form: form
            )
            guard response.status == 200,
                  let token = try? JSONDecoder().decode(TokenResponse.self, from: response.body),
                  !token.accessToken.isEmpty
            else {
                let info = APIErrorInfo(json: JSONValue.object(response.body))
                if info.code == "invalid_client" {
                    throw GGIDError.clientRejected
                }
                if response.status == 400 || response.status == 401 {
                    store.clearSession()
                    throw GGIDError.sessionExpired
                }
                if let error = GGIDError.common(response) {
                    throw error
                }
                throw GGIDError.invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text)
            }
            let session = makeSession(token, replacing: latest)
            try store.saveSession(session)
            return session
        }
    }

    /// Sign out: revoke the refresh token, then the access token (RFC 7009),
    /// and drop the stored session. The report says what the server confirmed
    /// - `false` means the token may outlive the sign-out, e.g. offline.
    @discardableResult
    public func signOut() async -> SignOutReport {
        guard let session = loadMatchingSession() else {
            return SignOutReport(accessTokenRevoked: false, refreshTokenRevoked: false)
        }
        var refreshTokenRevoked = false
        if let refresh = session.refreshToken?.nonEmpty {
            refreshTokenRevoked = (try? await revoke(refresh, type: "refresh_token")) ?? false
        }
        let accessTokenRevoked = (try? await revoke(session.accessToken, type: "access_token")) ?? false
        store.clearSession()
        return SignOutReport(accessTokenRevoked: accessTokenRevoked, refreshTokenRevoked: refreshTokenRevoked)
    }

    /// Revoke one token at `POST /oauth/revoke`. Returns `true` when the
    /// server accepted the revocation, `false` when the token was already
    /// ineffective. Transport, rate-limit and server errors propagate.
    public func revoke(_ token: String, type: String) async throws -> Bool {
        let response = try await api.postForm(
            config.endpoints.revoke,
            form: ["token": token, "token_type_hint": type, "client_id": config.clientID]
        )
        switch response.status {
        case 200:
            return true
        case 400:
            return false
        default:
            if let error = GGIDError.common(response) {
                throw error
            }
            throw GGIDError.invalidRequest(description: "HTTP \(response.status)")
        }
    }
}

/// Runs asynchronous jobs one at a time, in arrival order, across tasks.
///
/// `GGIDClient` is a struct that apps copy freely; every copy built from one
/// `init` shares this object, so a hundred simultaneous `validSession()` calls
/// produce one token refresh instead of a hundred (which would rotate the
/// refresh token under the other ninety-nine). The waiting callers re-read the
/// store and find the fresh session.
final class SingleFlight: @unchecked Sendable {
    private let lock = NSLock()
    private var tail: Task<Void, Never>?

    init() {}

    func run<T: Sendable>(_ work: @escaping @Sendable () async throws -> T) async throws -> T {
        // Read the predecessor, start the job and publish it as the new tail
        // in ONE critical section. With the read and the write apart, two
        // callers could both see no predecessor and both run their work - for
        // a refresh that rotates the token, the second run invalidates the
        // first caller's new session.
        let task: Task<T, Error> = lock.ggidWithLock {
            let previous = tail
            let started = Task<T, Error> {
                _ = await previous?.value
                return try await work()
            }
            tail = Task<Void, Never> {
                _ = try? await started.value
            }
            return started
        }
        return try await task.value
    }
}
