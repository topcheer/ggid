import Foundation
import XCTest
@testable import GGIDClient

// MARK: - Transport doubles

/// Answers requests from a script, in order, and records every request.
final class ScriptedTransport: HTTPTransport, @unchecked Sendable {
    private let lock = NSLock()
    private var script: [(HTTPRequest) -> HTTPResponse]
    private var responder: ((HTTPRequest) -> HTTPResponse)?
    private(set) var requests: [HTTPRequest] = []

    /// Fixed responses, consumed in order. Running out of script is a
    /// network failure, so an unexpected extra request fails the test loudly.
    init(_ responses: [HTTPResponse]) {
        script = responses.map { response in { _ in response } }
    }

    /// A responder that sees the request (needed when the answer must echo
    /// a value the SDK generated, such as `state`).
    init(responder: @escaping (HTTPRequest) -> HTTPResponse) {
        script = []
        self.responder = responder
    }

    func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        try lock.withLock {
            requests.append(request)
            if !script.isEmpty {
                return script.removeFirst()(request)
            }
            if let responder {
                return responder(request)
            }
            throw GGIDError.network(underlying: URLError(.notConnectedToInternet))
        }
    }
}

// MARK: - Fixtures

let testIssuer = URL(string: "https://auth.example.test")!

func makeConfig(
    flow: SignInFlow = .authorizationCode(redirectURI: "com.example.app:/callback"),
    scopes: [String] = ["openid", "profile", "offline_access"],
    automaticallyApproveConsent: Bool = false
) -> GGIDConfig {
    GGIDConfig(
        issuer: testIssuer,
        clientID: "gcid_test",
        tenantID: "11111111-1111-1111-1111-111111111111",
        scopes: scopes,
        flow: flow,
        automaticallyApproveConsent: automaticallyApproveConsent
    )
}

func makeClient(
    transport: HTTPTransport,
    config: GGIDConfig = makeConfig(),
    store: SessionStoring = InMemorySessionStore()
) throws -> GGIDClient {
    try GGIDClient(config: config, sessionStore: store, transport: transport)
}

func json(_ object: [String: Any], status: Int = 200, headers: [String: String] = ["Content-Type": "application/json"]) -> HTTPResponse {
    HTTPResponse(status: status, headers: headers, body: try! JSONSerialization.data(withJSONObject: object))
}

func html(_ body: String, status: Int = 200) -> HTTPResponse {
    HTTPResponse(status: status, headers: ["Content-Type": "text/html"], body: Data(body.utf8))
}

func apiError(_ status: Int, code: String, message: String, requestID: String? = nil) -> HTTPResponse {
    var envelope: [String: Any] = ["code": code, "message": message]
    if let requestID {
        envelope["request_id"] = requestID
    }
    return json(["error": envelope], status: status)
}

func tokenResponse(
    access: String = "access-1",
    refresh: String? = "refresh-1",
    idToken: String? = "id-token-1",
    expiresIn: Int = 900,
    scope: String? = "openid profile offline_access"
) -> HTTPResponse {
    var body: [String: Any] = [
        "access_token": access,
        "token_type": "Bearer",
        "expires_in": expiresIn,
    ]
    if let refresh {
        body["refresh_token"] = refresh
    }
    if let idToken {
        body["id_token"] = idToken
    }
    if let scope {
        body["scope"] = scope
    }
    return json(body)
}

func makeSession(
    expiresIn seconds: TimeInterval,
    refresh: String? = "refresh-1",
    idToken: String? = nil,
    clientID: String = "gcid_test",
    tenantID: String = "11111111-1111-1111-1111-111111111111"
) -> Session {
    Session(
        accessToken: "stored-access",
        refreshToken: refresh,
        idToken: idToken,
        expiresAt: Date().addingTimeInterval(seconds),
        scope: "openid profile offline_access",
        clientID: clientID,
        tenantID: tenantID
    )
}

/// A JWT-shaped string (three base64url parts) with the given payload. The
/// signature is garbage on purpose: the SDK never verifies it.
func fakeJWT(payload: [String: Any]) -> String {
    let header = PKCE.base64URL(Data(#"{"alg":"RS256"}"#.utf8))
    let body = PKCE.base64URL(try! JSONSerialization.data(withJSONObject: payload))
    return "\(header).\(body).c2lnbmF0dXJl"
}

/// A JWT-shaped ID token whose `exp` is `seconds` from now.
func fakeIDToken(expiresIn seconds: TimeInterval, subject: String = "user-1") -> String {
    fakeJWT(payload: ["sub": subject, "exp": Int(Date().addingTimeInterval(seconds).timeIntervalSince1970)])
}

/// Lock-protected string list a responder can append to from any task.
final class Recorder: @unchecked Sendable {
    private let lock = NSLock()
    private var storage: [String] = []

    func append(_ value: String) {
        lock.withLock { storage.append(value) }
    }

    var values: [String] {
        lock.withLock { storage }
    }
}

// MARK: - Request inspection

func formBody(_ request: HTTPRequest) -> [String: String] {
    guard let body = request.body, let text = String(data: body, encoding: .utf8) else { return [:] }
    var result: [String: String] = [:]
    for pair in text.split(separator: "&") {
        let parts = pair.split(separator: "=", maxSplits: 1).map(String.init)
        let key = (parts[0].replacingOccurrences(of: "+", with: " ")).removingPercentEncoding ?? parts[0]
        let raw = parts.count > 1 ? parts[1] : ""
        result[key] = (raw.replacingOccurrences(of: "+", with: " ")).removingPercentEncoding ?? raw
    }
    return result
}

func jsonBody(_ request: HTTPRequest) -> [String: Any] {
    guard let body = request.body else { return [:] }
    return (try? JSONSerialization.jsonObject(with: body)) as? [String: Any] ?? [:]
}

func query(_ request: HTTPRequest) -> [String: String] {
    let items = URLComponents(url: request.url, resolvingAgainstBaseURL: false)?.queryItems ?? []
    return Dictionary(items.map { ($0.name, $0.value ?? "") }, uniquingKeysWith: { _, last in last })
}

func form(_ data: Data?) -> [String: String] {
    guard let data else { return [:] }
    return formBody(HTTPRequest(method: "POST", url: testIssuer, body: data))
}

/// Extracts `code` / `state` from a redirect `Location`, like the SDK does.
func redirect(_ response: HTTPResponse) -> (code: String?, state: String?) {
    let location = response.header("Location") ?? ""
    let items = URLComponents(string: location)?.queryItems ?? []
    func first(_ name: String) -> String? {
        items.first { $0.name == name }?.value
    }
    return (first("code"), first("state"))
}

// MARK: - Assertion helpers

/// Asserts that `body` throws a ``GGIDError`` satisfying `check`.
func assertThrows<T>(
    file: StaticString = #filePath,
    line: UInt = #line,
    _ body: () async throws -> T,
    _ check: (GGIDError) -> Bool
) async {
    do {
        _ = try await body()
        XCTFail("expected an error", file: file, line: line)
    } catch let error as GGIDError {
        XCTAssertTrue(check(error), "unexpected error \(error)", file: file, line: line)
    } catch {
        XCTFail("unexpected error type \(error)", file: file, line: line)
    }
}

/// Extracts a `case` from a result, failing the test for any other case.
func signedIn(_ result: GGIDClient.SignInResult, file: StaticString = #filePath, line: UInt = #line) -> Session? {
    guard case .signedIn(let session) = result else {
        XCTFail("expected .signedIn, got \(result)", file: file, line: line)
        return nil
    }
    return session
}
