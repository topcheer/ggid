package router

import (
	"net/http"
	"testing"
)

// RFC 8628: a device asks for a code before it has any credential, so the
// authorization request must reach the OAuth service without a token. Until
// r263 the gateway listed only /api/v1/oauth/device; the name the discovery
// document advertises (/device_authorize) and the RFC name the CLI posts to
// (/device_authorization) answered 401 at the gateway, and no device could
// start the flow on them.
func TestRouter_DeviceAuthorizationRequestIsAnonymous(t *testing.T) {
	for _, path := range []string{"/api/v1/oauth/device", "/api/v1/oauth/device_authorization", "/api/v1/oauth/device_authorize"} {
		gw, backend := newUserInfoGateway(t)
		w := serveGateway(gw, http.MethodPost, path, "")
		calls := backend.snapshot()
		if len(calls) != 1 || calls[0] != "POST "+path+" | authorization=absent" {
			t.Errorf("POST %s without a token must reach the OAuth service, got status %d and backend calls %v", path, w.Code, calls)
		}
	}
}

// The two calls that turn a pending code into a token stay behind the JWT:
// the approving user is whoever the token names.
func TestRouter_DeviceApprovalNeedsAToken(t *testing.T) {
	for _, path := range []string{"/api/v1/oauth/device/approve", "/api/v1/oauth/device/verify"} {
		gw, backend := newUserInfoGateway(t)
		w := serveGateway(gw, http.MethodPost, path, "")
		if w.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without a token must be refused, got %d", path, w.Code)
		}
		if calls := backend.snapshot(); len(calls) != 0 {
			t.Errorf("POST %s without a token must not reach the OAuth service, got %v", path, calls)
		}
	}

	for _, path := range []string{"/api/v1/oauth/device/approve", "/api/v1/oauth/device/verify"} {
		gw, backend := newUserInfoGateway(t)
		token := signRouterToken(t, gw, routerAccessClaims("gcid_public_app"))
		serveGateway(gw, http.MethodPost, path, token)
		if calls := backend.snapshot(); len(calls) != 1 {
			t.Errorf("POST %s with a token must be forwarded, backend calls %v", path, calls)
		}
	}
}
