package server

// (#716 R75) regression pin: the passwordless config face echoes the PUT
// body back whole - it must sit behind the whole-handler platform:admin
// gate (#713 canon, hasAuthScope matcher) and cap echoed field sizes.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPasswordlessConfig_GateAndBounds_R716(t *testing.T) {
	s := &Handler{}

	call := func(method, scopes, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/auth/passwordless/config", strings.NewReader(body))
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		rr := httptest.NewRecorder()
		s.handlePasswordlessConfig(rr, req)
		return rr
	}

	if rr := call(http.MethodGet, "", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("GET without scope: want 403, got %d", rr.Code)
	}
	if rr := call(http.MethodPut, "", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("PUT without scope: want 403, got %d", rr.Code)
	}
	valid := `{"enabled_methods":["magic_link"],"magic_link_expiry_minutes":10,"passkey_rp_id":"ggid.example.com","webauthn_timeout_seconds":60}`
	if rr := call(http.MethodPut, "platform:admin", valid); rr.Code != http.StatusOK {
		t.Fatalf("valid PUT: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	if rr := call(http.MethodPut, "platform:admin", `{"magic_link_expiry_minutes":0,"webauthn_timeout_seconds":60}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("zero expiry: want 400, got %d", rr.Code)
	}
	if rr := call(http.MethodPut, "platform:admin", `{"magic_link_expiry_minutes":10,"webauthn_timeout_seconds":99999}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized webauthn timeout: want 400, got %d", rr.Code)
	}
	if rr := call(http.MethodGet, "platform:admin", ""); rr.Code != http.StatusOK {
		t.Fatalf("GET with scope: want 200, got %d", rr.Code)
	}
}
