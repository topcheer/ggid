import Foundation

/// Builds and sends the requests of the different ggid endpoints. Every
/// request carries the tenant header (the gateway derives the tenant context
/// from it) and the SDK's user agent.
struct APIClient: Sendable {
    let config: GGIDConfig
    let transport: HTTPTransport

    func get(_ url: URL, query: [String: String], followRedirects: Bool = true) async throws -> HTTPResponse {
        guard var components = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
            throw GGIDError.invalidConfiguration("endpoint URL cannot be parsed")
        }
        components.queryItems = query
            .sorted { $0.key < $1.key }
            .map { URLQueryItem(name: $0.key, value: $0.value) }
        guard let full = components.url else {
            throw GGIDError.invalidConfiguration("endpoint URL cannot carry a query")
        }
        return try await send(HTTPRequest(method: "GET", url: full, followRedirects: followRedirects))
    }

    func get(_ url: URL, followRedirects: Bool = true) async throws -> HTTPResponse {
        try await send(HTTPRequest(method: "GET", url: url, followRedirects: followRedirects))
    }

    func get(_ url: URL, bearer: String, followRedirects: Bool = true) async throws -> HTTPResponse {
        try await send(HTTPRequest(method: "GET", url: url, followRedirects: followRedirects), bearer: bearer)
    }

    func postForm(_ url: URL, form: [String: String]) async throws -> HTTPResponse {
        try await send(
            HTTPRequest(
                method: "POST",
                url: url,
                headers: ["Content-Type": "application/x-www-form-urlencoded"],
                body: Data(FormCoding.urlencode(form).utf8)
            )
        )
    }

    func postJSON(_ url: URL, json: [String: Any], bearer: String? = nil) async throws -> HTTPResponse {
        let body: Data
        do {
            body = try JSONSerialization.data(withJSONObject: json, options: [.sortedKeys])
        } catch {
            throw GGIDError.invalidConfiguration("request body could not be encoded")
        }
        return try await send(
            HTTPRequest(
                method: "POST",
                url: url,
                headers: ["Content-Type": "application/json", "Accept": "application/json"],
                body: body
            ),
            bearer: bearer
        )
    }

    func send(_ request: HTTPRequest, bearer: String? = nil) async throws -> HTTPResponse {
        var request = request
        var headers = request.headers
        headers["X-Tenant-ID"] = config.tenantID
        headers["Accept-Language"] = config.locale ?? "en"
        headers["User-Agent"] = GGIDClient.userAgent
        if let bearer {
            headers["Authorization"] = "Bearer \(bearer)"
        }
        request.headers = headers
        return try await transport.send(request)
    }
}

enum FormCoding {
    /// `application/x-www-form-urlencoded` (percent-encoding with `+` for
    /// spaces, as HTML forms and the OAuth endpoints expect).
    static func urlencode(_ form: [String: String]) -> String {
        form
            .sorted { $0.key < $1.key }
            .map { key, value in
                "\(escape(key))=\(escape(value))"
            }
            .joined(separator: "&")
    }

    static func escape(_ string: String) -> String {
        // `urlQueryAllowed` leaves `+`, `&`, `=`, `?` and `/` untouched, all of
        // which must be escaped inside a form value.
        var allowed = CharacterSet.alphanumerics
        allowed.insert(charactersIn: "-._~")
        return string.addingPercentEncoding(withAllowedCharacters: allowed) ?? string
    }
}
