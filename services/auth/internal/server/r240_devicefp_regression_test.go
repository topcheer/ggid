package server

// (#240/#242 R96) regressions: device-fingerprint register/list and biometric
// enroll/verify must bind to the authenticated caller. Body/query user_id may
// only name another user for callers with an admin scope; without an
// authenticated identity the endpoints fail closed.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r240Req(method, target string, body string) (*httptest.ResponseRecorder, *http.Request) {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	w := httptest.NewRecorder()
	return w, req
}

func TestDeviceFingerprint_RegisterMissingIdentityFailsClosed(t *testing.T) {
	h := &Handler{}
	w, req := r240Req(http.MethodPost, "/api/v1/auth/devices/register",
		`{"user_id":"victim-uuid","user_agent":"UA","plugins_hash":"h"}`)
	h.handleDeviceFingerprint(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#240 register without authenticated identity must fail closed (403), got %d", w.Code)
	}
}

func TestDeviceFingerprint_RegisterForOtherUserRejected(t *testing.T) {
	h := &Handler{}
	w, req := r240Req(http.MethodPost, "/api/v1/auth/devices/register",
		`{"user_id":"victim-uuid","user_agent":"UA","plugins_hash":"h"}`)
	req.Header.Set("X-User-ID", "attacker-uuid") // no admin scope
	h.handleDeviceFingerprint(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#240 register for another user without admin scope must be 403, got %d", w.Code)
	}
}

func TestDeviceFingerprint_ListMissingIdentityFailsClosed(t *testing.T) {
	h := &Handler{}
	w, req := r240Req(http.MethodGet, "/api/v1/auth/devices/list?user_id=victim-uuid", "")
	h.handleDeviceFingerprint(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#240 list without authenticated identity must fail closed (403), got %d", w.Code)
	}
}

func TestBiometricEnroll_MissingIdentityFailsClosed(t *testing.T) {
	h := &Handler{}
	w, req := r240Req(http.MethodPost, "/api/v1/auth/biometric/enroll",
		`{"user_id":"victim-uuid","template":"AAAA"}`)
	h.handleBiometricEnroll(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#242 enroll without authenticated identity must fail closed (403), got %d", w.Code)
	}
}

func TestBiometricVerify_ForOtherUserRejected(t *testing.T) {
	h := &Handler{}
	w, req := r240Req(http.MethodPost, "/api/v1/auth/biometric/verify",
		`{"user_id":"victim-uuid","template":"AAAA"}`)
	req.Header.Set("X-User-ID", "attacker-uuid") // no admin scope
	h.handleBiometricVerify(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#242 verify for another user without admin scope must be 403, got %d", w.Code)
	}
}
