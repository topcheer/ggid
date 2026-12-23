package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/i18n"
)

// newTestHandler creates a Handler with required fields initialized for testing.
func newTestHandler() *Handler {
	return &Handler{
		translator: i18n.NewTranslator("en"),
	}
}

func TestVerify_EmptyBody(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/verify", nil)
	rr := httptest.NewRecorder()
	h.verifyCredentials(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty body, got %d", rr.Code)
	}
}

func TestVerify_InvalidJSON(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/verify", strings.NewReader("not json"))
	rr := httptest.NewRecorder()
	h.verifyCredentials(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid JSON, got %d", rr.Code)
	}
}

func TestVerify_GetMethod(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/verify", nil)
	rr := httptest.NewRecorder()
	h.verifyCredentials(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for GET, got %d", rr.Code)
	}
}

func TestRegister_EmptyBody(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", nil)
	req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
	rr := httptest.NewRecorder()
	h.register(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty body, got %d", rr.Code)
	}
}

func TestRegister_GetMethod(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/register", nil)
	rr := httptest.NewRecorder()
	h.register(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for GET, got %d", rr.Code)
	}
}

func TestLogout_EmptyBody(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	rr := httptest.NewRecorder()
	h.logout(rr, req)
	// R71: logout needs a credential to act on. No Bearer token and no
	// refresh_token is an authentication failure, not a malformed body.
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for logout without credentials, got %d", rr.Code)
	}
}

func TestChangePassword_GetMethod(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/change-password", nil)
	rr := httptest.NewRecorder()
	h.changePassword(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for GET, got %d", rr.Code)
	}
}

func TestResetPassword_EmptyBody(t *testing.T) {
	h := newTestHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/reset-password", nil)
	rr := httptest.NewRecorder()
	h.resetPassword(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty body, got %d", rr.Code)
	}
}

// (#346 R161) Homoglyph/invisible unicode emails must be rejected at the
// register boundary: mail.ParseAddress is RFC 6532 and accepts U+00AD and
// Cyrillic homoglyphs that render pixel-identical to ASCII, defeating
// byte-level lower() uniqueness (near-duplicate impersonation accounts).
func TestRegister_NonASCIIEmailRejected(t *testing.T) {
	cases := []struct {
		name  string
		email string
	}{
		{"soft hyphen U+00AD", "admin\xC2\xAD@x.com"},
		{"cyrillic homoglyph", "\xD0\xB0dmin@x.com"},
		{"unicode domain", "admin@x\xE2\x82\xAC.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler()
			body := `{"username":"homer","password":"Passw0rd!123","email":"` + tc.email + `"}`
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Tenant-ID", "00000000-0000-0000-0000-000000000001")
			rr := httptest.NewRecorder()
			h.register(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Errorf("expected 400 for non-ASCII email %q, got %d body=%s", tc.email, rr.Code, rr.Body.String())
			}
		})
	}
}
