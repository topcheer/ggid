import Foundation

extension NSLock {
    /// `NSLock.withLock` only exists from iOS 16 / macOS 13; the core module
    /// targets iOS 15, so the same scoped lock is provided here. Because the
    /// body runs inside a synchronous function, Swift 6's "noasync" rule on
    /// `lock()` / `unlock()` is satisfied for callers in async contexts.
    func ggidWithLock<T>(_ body: () throws -> T) rethrows -> T {
        lock()
        defer { unlock() }
        return try body()
    }
}
