package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#456/#457/#458 R245) regression pins for the hasAdminScope-family fixes.

func TestKeyRotation_GETArmsRequireAdminScope(t *testing.T) {
	h := &Handler{}
	for _, arm := range []struct{ path, handler string }{
		{"/api/v1/admin/keys", "list"}, {"/api/v1/admin/keys/history", "history"},
	} {
		req := httptest.NewRequest(http.MethodGet, arm.path, nil) // no X-Scopes
		w := httptest.NewRecorder()
		if arm.handler == "list" {
			h.handleKeyList(w, req)
		} else {
			h.handleKeyHistory(w, req)
		}
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: unscoped GET got %d want 403", arm.handler, w.Code)
		}
		// with platform:admin the gate passes (503 = repo nil, gate proven open)
		req2 := httptest.NewRequest(http.MethodGet, arm.path, nil)
		req2.Header.Set("X-Scopes", "platform:admin") // (R487) key rotation gates are platform-level now
		w2 := httptest.NewRecorder()
		if arm.handler == "list" {
			h.handleKeyList(w2, req2)
		} else {
			h.handleKeyHistory(w2, req2)
		}
		if w2.Code == http.StatusForbidden {
			t.Errorf("%s: scoped GET must pass the gate", arm.handler)
		}
	}
}

func TestConsentDelegation_EchoWritesAreHonest501(t *testing.T) {
	h := &Handler{}
	cases := []struct {
		v string
		p string
		f func(w http.ResponseWriter, r *http.Request)
	}{
		{http.MethodPost, "/api/v1/auth/consent", h.handleConsent},
		{http.MethodDelete, "/api/v1/auth/consent", h.handleConsent},
		{http.MethodPost, "/api/v1/auth/delegation", h.handleDelegation},
		{http.MethodDelete, "/api/v1/auth/delegation", h.handleDelegation},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.v, c.p, nil)
		w := httptest.NewRecorder()
		c.f(w, req)
		if w.Code != http.StatusNotImplemented {
			t.Errorf("%s %s: got %d want 501 (body %s)", c.v, c.p, w.Code, w.Body.String())
		}
	}
	// GET arms stay honest-empty
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/consent", nil)
	w := httptest.NewRecorder()
	h.handleConsent(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"consents":[]`) {
		t.Fatalf("consent GET got %d %s", w.Code, w.Body.String())
	}
}

func TestBiometric_CrossUserRequiresPlatformAdmin(t *testing.T) {
	h := &Handler{}
	// enroll for another user with tenant:admin only -> 403
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/biometric/enroll",
		strings.NewReader(`{"user_id":"00000000-0000-0000-0000-000000000099","template":"AA=="}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000001")
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleBiometricEnroll(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin cross-user enroll: got %d want 403", w.Code)
	}
	// platform:admin passes the gate (400 template decode = past the gate)
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/biometric/enroll",
		strings.NewReader(`{"user_id":"00000000-0000-0000-0000-000000000099","template":"AA=="}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000001")
	req2.Header.Set("X-Scopes", "platform:admin")
	w2 := httptest.NewRecorder()
	h.handleBiometricEnroll(w2, req2)
	if w2.Code == http.StatusForbidden {
		t.Fatal("platform:admin cross-user enroll must pass the ownership gate")
	}
}

func TestDeviceBind_IdentityFromClaimsNotHeader(t *testing.T) {
	h := &Handler{}
	// spoofed X-User-ID with no token -> 401 (was: binding attributed to victim)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/bind-device",
		strings.NewReader(`{"token_jti":"jti1","fingerprint":"0123456789abcdef0123456789abcdef"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000099")
	w := httptest.NewRecorder()
	h.handleDeviceBind(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed bind: got %d want 401", w.Code)
	}
}
