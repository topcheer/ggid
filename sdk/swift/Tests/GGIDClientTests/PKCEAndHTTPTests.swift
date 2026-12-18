import Foundation
import XCTest
@testable import GGIDClient

final class PKCETests: XCTestCase {
    func testChallengeMatchesRFC7636Vector() {
        // RFC 7636 appendix B.
        XCTAssertEqual(
            PKCE.challenge(for: "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"),
            "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
        )
    }

    func testVerifierAndStateShape() {
        let verifier = PKCE.verifier()
        XCTAssertEqual(verifier.count, 86)
        XCTAssertTrue(verifier.allSatisfy { $0.isLetter || $0.isNumber || $0 == "-" || $0 == "_" })
        XCTAssertNotEqual(verifier, PKCE.verifier())
        XCTAssertEqual(PKCE.state().count, 32)
        XCTAssertEqual(PKCE.nonce().count, 32)
        XCTAssertNotEqual(PKCE.state(), PKCE.nonce())
    }

    func testBase64URLRoundTrip() {
        XCTAssertEqual(PKCE.base64URL(Data([0xfb, 0xff, 0xbf])), "-_-_")
        XCTAssertEqual(PKCE.base64URL(Data([0xff])), "_w")
        XCTAssertEqual(PKCE.base64URLDecode("-_-_"), Data([0xfb, 0xff, 0xbf]))
        XCTAssertEqual(PKCE.base64URLDecode("_w"), Data([0xff]))
    }
}

final class HTTPValueTests: XCTestCase {
    func testHeaderLookupIsCaseInsensitive() {
        let response = HTTPResponse(status: 200, headers: ["content-type": "application/json", "Location": "x"])
        XCTAssertEqual(response.header("Content-Type"), "application/json")
        XCTAssertEqual(response.header("location"), "x")
        XCTAssertTrue(response.isJSON)
        XCTAssertNil(response.header("Retry-After"))
    }

    func testRetryAfterSeconds() {
        XCTAssertEqual(HTTPResponse(status: 429, headers: ["Retry-After": "120"]).retryAfterSeconds, 120)
        XCTAssertEqual(HTTPResponse(status: 429, headers: ["Retry-After": " 0"]).retryAfterSeconds, 0)
        XCTAssertNil(HTTPResponse(status: 429, headers: ["Retry-After": "soon"]).retryAfterSeconds)
        XCTAssertNil(HTTPResponse(status: 429).retryAfterSeconds)
    }

    func testRetryAfterHTTPDateIsMeasuredFromNow() {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "GMT")!
        // 2026-12-15T07:28:00Z, a Tuesday.
        let now = calendar.date(from: DateComponents(year: 2026, month: 12, day: 15, hour: 7, minute: 28, second: 0))!
        let response = HTTPResponse(status: 429, headers: ["Retry-After": "Tue, 15 Dec 2026 07:30:00 GMT"])
        XCTAssertEqual(response.retryAfterSeconds(now: now), 120)
        // A date in the past means "retry now", not a negative wait.
        let past = HTTPResponse(status: 429, headers: ["Retry-After": "Mon, 14 Dec 2026 07:00:00 GMT"])
        XCTAssertEqual(past.retryAfterSeconds(now: now), 0)
        // Obsolete asctime format (RFC 9110 5.6.7) is accepted too.
        let asctime = HTTPResponse(status: 429, headers: ["Retry-After": "Tue Dec 15 07:28:30 2026"])
        XCTAssertEqual(asctime.retryAfterSeconds(now: now), 30)
        // Negative or malformed values are refused rather than parsed as something else.
        XCTAssertNil(HTTPResponse(status: 429, headers: ["Retry-After": "-5"]).retryAfterSeconds(now: now))
        XCTAssertNil(HTTPResponse(status: 429, headers: ["Retry-After": "Tue, 15 Dec 2026"]).retryAfterSeconds(now: now))
    }

    func testFormEncodingEscapesReservedCharacters() {
        // Space is sent as %20 (accepted by every form parser, unlike '+' it survives re-encoding).
        XCTAssertEqual(FormCoding.escape("a b&c=d+e/f?g~h-i_j"), "a%20b%26c%3Dd%2Be%2Ff%3Fg~h-i_j")
        XCTAssertEqual(FormCoding.urlencode(["z": "1", "a": "x y"]), "a=x%20y&z=1")
    }

    func testCommonErrorMapping() {
        XCTAssertEqual(GGIDError.common(HTTPResponse(status: 429, headers: ["Retry-After": "30"])), .rateLimited(retryAfter: 30))
        XCTAssertEqual(
            GGIDError.common(apiError(503, code: "UNAVAILABLE", message: "db down", requestID: "req-9")),
            .serverError(status: 503, requestID: "req-9")
        )
        XCTAssertEqual(GGIDError.common(HTTPResponse(status: 500)), .serverError(status: 500, requestID: nil))
        XCTAssertNil(GGIDError.common(HTTPResponse(status: 400)))
    }

    func testErrorEnvelopeVariants() {
        // OAuth: top-level strings.
        var info = APIErrorInfo(json: JSONValue.object(json(["error": "invalid_grant", "error_description": "authentication failed"]).body))
        XCTAssertEqual(info.code, "invalid_grant")
        XCTAssertEqual(info.description, "authentication failed")
        XCTAssertEqual(info.text, "authentication failed")
        // API: nested envelope with request id.
        info = APIErrorInfo(json: JSONValue.object(apiError(401, code: "UNAUTHENTICATED", message: "invalid credentials", requestID: "r1").body))
        XCTAssertEqual(info.code, "UNAUTHENTICATED")
        XCTAssertEqual(info.message, "invalid credentials")
        XCTAssertEqual(info.requestID, "r1")
        XCTAssertTrue(info.mentions("Credentials"))
        // Plain string body (gateway 502 text).
        info = APIErrorInfo(json: JSONValue.object(Data("bad gateway".utf8)))
        XCTAssertNil(info.code)
        XCTAssertEqual(info.text, "")
    }
}

final class APIClientTests: XCTestCase {
    func testEveryRequestCarriesTenantLanguageAndUserAgent() async throws {
        let transport = ScriptedTransport([HTTPResponse(status: 200)])
        let api = APIClient(config: makeConfig(), transport: transport)
        _ = try await api.postForm(testIssuer.appendingPathComponent("oauth/token"), form: ["grant_type": "x", "q": "a b&c"])
        let request = transport.requests[0]
        XCTAssertEqual(request.method, "POST")
        XCTAssertEqual(request.headers["X-Tenant-ID"], "11111111-1111-1111-1111-111111111111")
        XCTAssertEqual(request.headers["Accept-Language"], "en")
        XCTAssertEqual(request.headers["User-Agent"], "ggid-swift-sdk/\(GGIDClient.version)")
        XCTAssertEqual(request.headers["Content-Type"], "application/x-www-form-urlencoded")
        XCTAssertEqual(formBody(request), ["grant_type": "x", "q": "a b&c"])
        XCTAssertNil(request.headers["Authorization"])
    }

    func testBearerIsAttached() async throws {
        let transport = ScriptedTransport([HTTPResponse(status: 200)])
        let api = APIClient(config: makeConfig(), transport: transport)
        _ = try await api.get(testIssuer, bearer: "tok")
        XCTAssertEqual(transport.requests[0].headers["Authorization"], "Bearer tok")
    }

    func testJSONBodyIsEncodedAndQuerySorted() async throws {
        let transport = ScriptedTransport([HTTPResponse(status: 200), HTTPResponse(status: 200)])
        let api = APIClient(config: makeConfig(), transport: transport)
        _ = try await api.postJSON(testIssuer, json: ["b": 1, "a": "x"])
        XCTAssertEqual(jsonBody(transport.requests[0]) as NSDictionary, ["a": "x", "b": 1] as NSDictionary)
        _ = try await api.get(testIssuer.appendingPathComponent("oauth/authorize"), query: ["b": "2", "a": "x y"], followRedirects: false)
        let request = transport.requests[1]
        XCTAssertEqual(query(request), ["a": "x y", "b": "2"])
        XCTAssertFalse(request.followRedirects)
    }
}

/// Serves a 302 at `/oauth/authorize` and a 200 JSON everywhere else, so the
/// real `URLSessionTransport` can be exercised without a network.
final class RedirectStubProtocol: URLProtocol {
    nonisolated(unsafe) static var requestedPaths: [String] = []

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let url = request.url!
        Self.requestedPaths.append(url.path)
        if url.path == "/oauth/authorize" {
            let target = URL(string: "https://auth.example.test/callback?code=abc&state=s1")!
            let response = HTTPURLResponse(url: url, statusCode: 302, httpVersion: nil, headerFields: ["Location": target.absoluteString])!
            client?.urlProtocol(self, wasRedirectedTo: URLRequest(url: target), redirectResponse: response)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocolDidFinishLoading(self)
        } else {
            let response = HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: Data("{\"ok\":true}".utf8))
            client?.urlProtocolDidFinishLoading(self)
        }
    }

    override func stopLoading() {}
}

final class URLSessionTransportTests: XCTestCase {
    private func makeTransport() -> URLSessionTransport {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [RedirectStubProtocol.self]
        return URLSessionTransport(session: URLSession(configuration: configuration))
    }

    func testRefusesRedirectWhenAskedAndFollowsOtherwise() async throws {
        let transport = makeTransport()
        let authorize = testIssuer.appendingPathComponent("oauth/authorize")

        RedirectStubProtocol.requestedPaths = []
        let unfollowed = try await transport.send(HTTPRequest(method: "GET", url: authorize, followRedirects: false))
        XCTAssertEqual(unfollowed.status, 302)
        XCTAssertEqual(unfollowed.header("Location"), "https://auth.example.test/callback?code=abc&state=s1")
        XCTAssertEqual(RedirectStubProtocol.requestedPaths, ["/oauth/authorize"])

        RedirectStubProtocol.requestedPaths = []
        let followed = try await transport.send(HTTPRequest(method: "GET", url: authorize))
        XCTAssertEqual(followed.status, 200)
        XCTAssertEqual(String(data: followed.body, encoding: .utf8), "{\"ok\":true}")
        XCTAssertEqual(RedirectStubProtocol.requestedPaths, ["/oauth/authorize", "/callback"])
    }

    func testTransportFailuresAreWrappedAsNetworkErrors() async {
        let transport = URLSessionTransport(session: URLSession(configuration: .ephemeral), defaultTimeout: 3)
        await assertThrows({ try await transport.send(HTTPRequest(method: "GET", url: URL(string: "http://127.0.0.1:9/nothing")!)) }) { error in
            guard case .network = error else { return false }
            return error.underlyingError is URLError
        }
    }
}
