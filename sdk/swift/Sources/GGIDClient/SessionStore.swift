import Foundation

/// Where ``Session`` is kept between app launches.
public protocol SessionStoring: Sendable {
    /// The persisted session, or `nil` when signed out (or unreadable).
    func loadSession() -> Session?
    func saveSession(_ session: Session) throws
    func clearSession()
}

/// Process-lifetime store for tests and for apps that keep the session elsewhere.
public final class InMemorySessionStore: SessionStoring, @unchecked Sendable {
    // Plain NSLock + the iOS 15 scoped-lock helper (Compatibility.swift) so
    // the core module stays available on iOS 15 / macOS 13.
    private let lock = NSLock()
    private var session: Session?

    public init(initialSession: Session? = nil) {
        session = initialSession
    }

    public func loadSession() -> Session? {
        lock.ggidWithLock { session }
    }

    public func saveSession(_ session: Session) throws {
        lock.ggidWithLock { self.session = session }
    }

    public func clearSession() {
        lock.ggidWithLock { session = nil }
    }
}
