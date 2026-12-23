import Foundation

// Browser-less hosted login: verify -> auth_ticket -> authorize (302 not
// followed, code read from Location) -> PKCE token exchange.
extension GGIDClient {
    enum VerifyOutcome: Sendable {
        case ticket(String)
        case mfaRequired
        case passwordChangeRequired(userID: String)
        case failed(GGIDError)
    }

    enum AuthorizeOutcome: Sendable {
        case code(code: String, state: String?)
        case consentRequired(ConsentRequest)
        case ticketRejected
        case failed(GGIDError)
    }

    /// `POST /api/v1/auth/verify` - the credential check the hosted login
    /// page performs. On success the server answers an `auth_ticket`.
    func verify(username: String, password: String, mfaCode: String?) async throws -> VerifyOutcome {
        var body: [String: Any] = [
            "username": username,
            "password": password,
            "tenant_id": config.tenantID,
        ]
        if let mfaCode, !mfaCode.isEmpty {
            body["mfa_code"] = mfaCode
        }
        let response = try await api.postJSON(config.endpoints.verify, json: body)
        return Self.parseVerify(response, mfaCodeSupplied: mfaCode?.isEmpty == false)
    }

    static func parseVerify(_ response: HTTPResponse, mfaCodeSupplied: Bool) -> VerifyOutcome {
        let json = JSONValue.object(response.body)
        let info = APIErrorInfo(json: json)
        switch response.status {
        case 200:
            if JSONValue.bool(json, "must_change_password") == true {
                return .passwordChangeRequired(userID: json["user_id"] as? String ?? "")
            }
            if let ticket = json["auth_ticket"] as? String, !ticket.isEmpty {
                return .ticket(ticket)
            }
            // 200 without a ticket: the server could not mint one (Redis down).
            return .failed(.serverError(status: 503, requestID: info.requestID))
        case 401:
            if mfaCodeSupplied || info.mentions("mfa") {
                return .failed(.invalidMFACode)
            }
            return .failed(.invalidCredentials(remainingAttempts: JSONValue.int(json, "remaining_attempts")))
        case 403:
            if info.mentions("mfa") {
                return .mfaRequired
            }
            return .failed(.invalidRequest(description: info.text.isEmpty ? "HTTP 403" : info.text))
        case 423:
            return .failed(.accountLocked(retryAfter: JSONValue.int(json, "retry_after").map(TimeInterval.init)))
        default:
            if let error = GGIDError.common(response) {
                return .failed(error)
            }
            return .failed(.invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text))
        }
    }

    /// Ticket in hand: call the authorization endpoint and exchange the code.
    func authorizationCodeSignIn(ticket: String) async throws -> SignInResult {
        guard let redirectURI = config.redirectURI else {
            throw GGIDError.invalidConfiguration("the authorizationCode flow needs a redirect URI")
        }
        let verifier = PKCE.verifier()
        let state = PKCE.state()
        let nonce = PKCE.nonce()
        let response = try await api.get(
            config.endpoints.authorize,
            query: [
                "response_type": "code",
                "client_id": config.clientID,
                "redirect_uri": redirectURI,
                "scope": config.scopeString,
                "state": state,
                "nonce": nonce,
                "code_challenge": PKCE.challenge(for: verifier),
                "code_challenge_method": "S256",
                "auth_ticket": ticket,
            ],
            followRedirects: false
        )
        switch Self.parseAuthorize(
            response,
            fallbackState: state,
            verifier: verifier,
            redirectURI: redirectURI,
            issuer: config.issuer,
            defaultScopes: config.scopes
        ) {
        case .code(let code, let returnedState):
            guard returnedState == state else {
                throw GGIDError.invalidState
            }
            return .signedIn(try await exchangeCode(code, verifier: verifier, redirectURI: redirectURI, expectedNonce: nonce))
        case .consentRequired(let consent):
            if config.automaticallyApproveConsent {
                return .signedIn(try await approveConsent(consent))
            }
            return .consentRequired(consent)
        case .ticketRejected:
            throw GGIDError.authTicketRejected
        case .failed(let error):
            throw error
        }
    }

    /// Query parameters of a `Location` header, decoded like a form: the
    /// server encodes redirect parameters with `url.Values.Encode`, where `+`
    /// is a space (unlike `URLComponents`, which leaves it as a plus).
    static func locationQuery(_ location: String) -> [String: String] {
        guard let start = location.firstIndex(of: "?") else { return [:] }
        var query = location[location.index(after: start)...]
        if let fragment = query.firstIndex(of: "#") {
            query = query[..<fragment]
        }
        var result: [String: String] = [:]
        for pair in query.split(separator: "&") {
            let parts = pair.split(separator: "=", maxSplits: 1, omittingEmptySubsequences: false).map(String.init)
            result[formDecode(parts[0])] = parts.count > 1 ? formDecode(parts[1]) : ""
        }
        return result
    }

    static func formDecode(_ value: String) -> String {
        (value.replacingOccurrences(of: "+", with: " ").removingPercentEncoding) ?? value
    }

    static func parseAuthorize(
        _ response: HTTPResponse,
        fallbackState: String,
        verifier: String,
        redirectURI: String,
        issuer: URL,
        defaultScopes: [String]
    ) -> AuthorizeOutcome {
        if (300...399).contains(response.status) {
            let location = response.header("Location") ?? ""
            let query = Self.locationQuery(location)
            if let code = query["code"], !code.isEmpty {
                return .code(code: code, state: query["state"])
            }
            if let error = query["error"] {
                let description = [error, query["error_description"]].compactMap { $0 }.joined(separator: ": ")
                return .failed(.invalidRequest(description: description))
            }
            return .failed(.invalidResponse)
        }
        let json = JSONValue.object(response.body)
        let info = APIErrorInfo(json: json)
        if response.status == 200 {
            // A 200 without JSON is the hosted login page: the ticket was not honoured.
            guard response.isJSON else {
                return .ticketRejected
            }
            if json["status"] as? String == "consent_required" {
                guard let relative = json["consent_url"] as? String,
                      let url = URL(string: relative, relativeTo: issuer)?.absoluteURL
                else {
                    return .failed(.invalidResponse)
                }
                let request = ConsentRequest(
                    consentURL: url,
                    clientID: json["client_id"] as? String,
                    clientName: json["client_name"] as? String,
                    requestedScopes: json["requested_scopes"] as? [String] ?? defaultScopes,
                    state: json["state"] as? String ?? fallbackState,
                    verifier: verifier,
                    redirectURI: redirectURI
                )
                return .consentRequired(request)
            }
            return .failed(.invalidRequest(description: info.text.isEmpty ? "HTTP 200" : info.text))
        }
        if let error = GGIDError.common(response) {
            return .failed(error)
        }
        switch info.code {
        case "invalid_client", "unauthorized_client":
            return .failed(.clientRejected)
        case "invalid_request" where info.mentions("redirect_uri") || info.mentions("redirect uri"):
            return .failed(.invalidConfiguration(info.text))
        default:
            return .failed(.invalidRequest(description: info.text.isEmpty ? "HTTP \(response.status)" : info.text))
        }
    }

    /// Complete a sign-in that answered ``SignInResult/consentRequired(_:)``:
    /// fetch `consentURL` (the server records the approval and redirects with
    /// the code) and exchange the code.
    public func approveConsent(_ consent: ConsentRequest) async throws -> Session {
        let response = try await api.get(consent.consentURL, followRedirects: false)
        switch Self.parseAuthorize(
            response,
            fallbackState: consent.state,
            verifier: consent.verifier,
            redirectURI: consent.redirectURI,
            issuer: config.issuer,
            defaultScopes: consent.requestedScopes
        ) {
        case .code(let code, let returnedState):
            guard returnedState == consent.state else {
                throw GGIDError.invalidState
            }
            return try await exchangeCode(code, verifier: consent.verifier, redirectURI: consent.redirectURI, expectedNonce: nil, signInProvider: consent.signInProvider)
        case .consentRequired:
            throw GGIDError.invalidResponse
        case .ticketRejected:
            throw GGIDError.authTicketRejected
        case .failed(let error):
            throw error
        }
    }

    func exchangeCode(
        _ code: String,
        verifier: String,
        redirectURI: String,
        expectedNonce: String?,
        signInProvider: String? = nil
    ) async throws -> Session {
        let response = try await api.postForm(
            config.endpoints.token,
            form: [
                "grant_type": "authorization_code",
                "code": code,
                "redirect_uri": redirectURI,
                "client_id": config.clientID,
                "code_verifier": verifier,
            ]
        )
        guard response.status == 200,
              let token = try? JSONDecoder().decode(TokenResponse.self, from: response.body),
              !token.accessToken.isEmpty
        else {
            let info = APIErrorInfo(json: JSONValue.object(response.body))
            if let error = GGIDError.common(response) {
                throw error
            }
            switch info.code {
            case "invalid_client":
                throw GGIDError.clientRejected
            default:
                // invalid_grant: the code expired (10 min), was already used, or the
                // PKCE verifier / redirect_uri did not match. Signing in again is the remedy.
                throw GGIDError.authTicketRejected
            }
        }
        let session = makeSession(token, replacing: nil, signInProvider: signInProvider)
        if let expectedNonce, let claims = session.idTokenClaims, let echoed = claims.nonce, echoed != expectedNonce {
            throw GGIDError.invalidState
        }
        try store.saveSession(session)
        return session
    }

    func makeSession(_ token: TokenResponse, replacing previous: Session?, signInProvider: String? = nil) -> Session {
        Session(
            accessToken: token.accessToken,
            refreshToken: token.refreshToken?.nonEmpty ?? previous?.refreshToken,
            idToken: token.idToken?.nonEmpty ?? previous?.idToken,
            expiresAt: Date().addingTimeInterval(TimeInterval(max(token.expiresIn, 0))),
            scope: token.scope?.nonEmpty ?? previous?.scope ?? config.scopeString,
            clientID: config.clientID,
            tenantID: config.tenantID,
            signInProvider: signInProvider
        )
    }
}
