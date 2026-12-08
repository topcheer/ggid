import Foundation
import os

/// Where ``Session`` is kept between app launches.
public protocol SessionStoring: Sendable {
    /// The persisted session, or `nil` when signed out (or unreadable).
    func loadSession() -> Session?
    func saveSession(_ session: Session) throws
    func clearSession()
}

/// Process-lifetime store for tests and for apps that keep the session elsewhere.
public final class InMemorySessionStore: SessionStoring {
    private let state: OSAllocatedUnfairLock<Session?>

    public init(initialSession: Session? = nil) {
        state = OSAllocatedUnfairLock(initialState: initialSession)
    }

    public func loadSession() -> Session? {
        state.withLock { $0 }
    }

    public func saveSession(_ session: Session) throws {
        state.withLock { $0 = session }
    }

    public func clearSession() {
        state.withLock { $0 = nil }
    }
}
