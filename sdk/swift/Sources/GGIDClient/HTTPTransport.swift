import Foundation

/// A single HTTP request, independent of any networking stack.
///
/// `GGIDClient` builds these and hands them to an ``HTTPTransport``; tests
/// substitute a scripted transport instead of stubbing `URLProtocol`.
public struct HTTPRequest: Sendable, Equatable {
    public var method: String
    public var url: URL
    public var headers: [String: String]
    public var body: Data?
    /// Per-request timeout in seconds; `nil` uses the transport default.
    public var timeout: TimeInterval?
    /// When `false`, a 3xx response is returned to the caller instead of
    /// being followed. The authorization endpoint's 302 carries the code in
    /// `Location`, so the sign-in flow must see it.
    public var followRedirects: Bool

    public init(
        method: String,
        url: URL,
        headers: [String: String] = [:],
        body: Data? = nil,
        timeout: TimeInterval? = nil,
        followRedirects: Bool = true
    ) {
        self.method = method
        self.url = url
        self.headers = headers
        self.body = body
        self.timeout = timeout
        self.followRedirects = followRedirects
    }
}

public struct HTTPResponse: Sendable {
    public let status: Int
    public let headers: [String: String]
    public let body: Data

    public init(status: Int, headers: [String: String] = [:], body: Data = Data()) {
        self.status = status
        self.headers = headers
        self.body = body
    }

    /// Case-insensitive header lookup.
    public func header(_ name: String) -> String? {
        headers.first { $0.key.caseInsensitiveCompare(name) == .orderedSame }?.value
    }

    public var contentType: String? {
        header("Content-Type")?.lowercased()
    }

    public var isJSON: Bool {
        contentType?.contains("json") == true
    }

    /// `Retry-After` as a number of seconds: a delta-seconds value as is, or
    /// an HTTP-date (RFC 9110) measured against `now` (never negative).
    public var retryAfterSeconds: TimeInterval? {
        retryAfterSeconds(now: Date())
    }

    func retryAfterSeconds(now: Date) -> TimeInterval? {
        guard let raw = header("Retry-After")?.trimmingCharacters(in: .whitespaces), !raw.isEmpty else {
            return nil
        }
        if let seconds = Double(raw), seconds >= 0 {
            return seconds
        }
        guard let date = Self.httpDate(raw) else { return nil }
        return max(0, date.timeIntervalSince(now))
    }

    /// IMF-fixdate / obsolete HTTP-date formats, all read as GMT.
    static func httpDate(_ raw: String) -> Date? {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = TimeZone(identifier: "GMT")
        let formats = [
            "EEE, dd MMM yyyy HH:mm:ss zzz",
            "EEEE, dd MMM yyyy HH:mm:ss zzz",
            "EEE MMM dd HH:mm:ss yyyy",
        ]
        for format in formats {
            formatter.dateFormat = format
            if let date = formatter.date(from: raw) {
                return date
            }
        }
        return nil
    }
}

/// Performs HTTP requests. The default implementation wraps `URLSession`.
public protocol HTTPTransport: Sendable {
    func send(_ request: HTTPRequest) async throws -> HTTPResponse
}

/// ``HTTPTransport`` on top of `URLSession`.
///
/// Redirects are followed only when the request asks for it
/// (``HTTPRequest/followRedirects``); otherwise the 3xx is returned as-is.
public struct URLSessionTransport: HTTPTransport {
    private let session: URLSession
    private let defaultTimeout: TimeInterval

    public init(session: URLSession = .shared, defaultTimeout: TimeInterval = 30) {
        self.session = session
        self.defaultTimeout = defaultTimeout
    }

    public func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        var urlRequest = URLRequest(
            url: request.url,
            cachePolicy: .reloadIgnoringLocalCacheData,
            timeoutInterval: request.timeout ?? defaultTimeout
        )
        urlRequest.httpMethod = request.method
        urlRequest.httpBody = request.body
        for (field, value) in request.headers {
            urlRequest.setValue(value, forHTTPHeaderField: field)
        }
        do {
            let data: Data
            let response: URLResponse
            if request.followRedirects {
                (data, response) = try await session.data(for: urlRequest)
            } else {
                (data, response) = try await session.data(for: urlRequest, delegate: RedirectRefusingDelegate())
            }
            guard let http = response as? HTTPURLResponse else {
                throw GGIDError.invalidResponse
            }
            var headers: [String: String] = [:]
            for (key, value) in http.allHeaderFields {
                if let key = key as? String, let value = value as? String {
                    headers[key] = value
                }
            }
            return HTTPResponse(status: http.statusCode, headers: headers, body: data)
        } catch let error as GGIDError {
            throw error
        } catch {
            throw GGIDError.network(underlying: error)
        }
    }
}

/// Stateless per-task delegate that surfaces redirects to the caller.
private final class RedirectRefusingDelegate: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest
    ) async -> URLRequest? {
        nil
    }
}
