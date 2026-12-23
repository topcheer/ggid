package router

import (
	"net/http"
	"testing"
)

// The verification mail carries a link to /api/v1/auth/verify-email. It is
// opened by a browser that holds no token - sign-in waits for the link while
// the email-verification switch is on - and the request for a new mail comes
// from the same signed-out person. Until r265 the gateway listed none of them,
// so the mailed link answered 401 and nobody could finish a sign-up.
func TestRouter_EmailVerificationIsAnonymous(t *testing.T) {
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/auth/verify-email"},
		{http.MethodPost, "/api/v1/auth/verify-email"},
		{http.MethodPost, "/api/v1/auth/email/verify"},
		{http.MethodPost, "/api/v1/auth/send-verification"},
		{http.MethodPost, "/api/v1/auth/email/resend"},
	} {
		gw, backend := newUserInfoGateway(t)
		w := serveGateway(gw, c.method, c.path, "")
		calls := backend.snapshot()
		if len(calls) != 1 || calls[0] != c.method+" "+c.path+" | authorization=absent" {
			t.Errorf("%s %s without a token must reach the auth service, got status %d and backend calls %v", c.method, c.path, w.Code, calls)
		}
	}
}

// The exact match opens the link alone. What sits next to it - moving an
// account to another address, the sign-in history - stays behind the token.
func TestRouter_EmailVerificationNeighboursNeedAToken(t *testing.T) {
	for _, path := range []string{
		"/api/v1/auth/verify-email-change",
		"/api/v1/auth/email/change",
		"/api/v1/auth/login-attempts",
	} {
		gw, backend := newUserInfoGateway(t)
		w := serveGateway(gw, http.MethodPost, path, "")
		if w.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without a token must be refused, got %d", path, w.Code)
		}
		if calls := backend.snapshot(); len(calls) != 0 {
			t.Errorf("POST %s without a token must not reach the auth service, got %v", path, calls)
		}
	}
}
