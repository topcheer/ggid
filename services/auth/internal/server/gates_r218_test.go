package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#421 R218) trust-store CA/cert write faces + key rotation require admin.
func TestTrustStoreAndKeyRotation_AdminGates(t *testing.T) {
	ts := &TrustStoreHandler{}
	body := `{"name":"ca","pem_data":"-----BEGIN CERTIFICATE-----"}`

	for _, tc := range []struct {
		method string
		path   string
		scopes string
		want   int
	}{{http.MethodPost, "/api/v1/auth/trust-store/cas", "", http.StatusForbidden},
		{http.MethodDelete, "/api/v1/auth/trust-store/cas/" + uuid.New().String(), "", http.StatusForbidden},
		{http.MethodGet, "/api/v1/auth/trust-store/cas", "", -1},
		{http.MethodPost, "/api/v1/auth/certificates", "", http.StatusForbidden},
		{http.MethodDelete, "/api/v1/auth/certificates/" + uuid.New().String(), "", http.StatusForbidden}} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(body))
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		// nil-store handlers may panic once the gate passes; a panic means
		// the request reached the handler (gate did NOT fire).
		passed := func() (p bool) {
			defer func() {
				if recover() != nil {
					p = true
				}
			}()
			if strings.Contains(tc.path, "/trust-store/") {
				ts.HandleTrustStoreCAs(rr, req)
			} else {
				ts.HandleCertificates(rr, req)
			}
			return rr.Code != http.StatusForbidden
		}()
		if tc.want == http.StatusForbidden && passed {
			t.Fatalf("%s %s: expected gate 403, got %d: %s (#421)", tc.method, tc.path, rr.Code, rr.Body.String())
		}
		if tc.want == -1 && !passed {
			t.Fatalf("%s %s: gate must not fire, got %d: %s (#421)", tc.method, tc.path, rr.Code, rr.Body.String())
		}
	}

	// Key rotation: non-admin 403 (defense-in-depth beyond the gateway prefix).
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/keys/rotate/jwt_signing", strings.NewReader("{}"))
	rr := httptest.NewRecorder()
	h.handleKeyRotate(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("key rotate non-admin: got %d want 403 (#421)", rr.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/keys/rotate/jwt_signing", strings.NewReader("{}"))
	req.Header.Set("X-Scopes", "platform:admin")
	rr = httptest.NewRecorder()
	h.handleKeyRotate(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("key rotate admin must pass the gate (#421)")
	}
}

// (#422 R218) vault: key validation + caps + per-user eviction.
func TestCredentialVault_ValidationAndCap(t *testing.T) {
	h := &Handler{}
	owner := uuid.New().String()

	// Invalid uuid -> 400.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/credential-vault",
		strings.NewReader(`{"user_id":"attacker-string","key":"k","value":"v"}`))
	req.Header.Set("X-User-ID", "attacker-string")
	rr := httptest.NewRecorder()
	h.handleCredentialVault(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("vault invalid uuid: got %d want 400 (#422)", rr.Code)
	}

	// Oversized key -> 400.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/credential-vault",
		strings.NewReader(`{"user_id":"`+owner+`","key":"`+strings.Repeat("k", 129)+`","value":"v"}`))
	req.Header.Set("X-User-ID", owner)
	rr = httptest.NewRecorder()
	h.handleCredentialVault(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("vault long key: got %d want 400 (#422)", rr.Code)
	}
}

// (#423 R218) unknown sessions sub-paths now 404 instead of being treated
// as re-evaluate keys.
func TestSessionReevaluate_SuffixContract(t *testing.T) {
	h := &Handler{}
	for _, path := range []string{
		"/api/v1/auth/sessions/some-unknown-subresource",
		"/api/v1/auth/sessions/sess-1/reevaluate/extra",
	} {
		req := httptest.NewRequest(http.MethodPost, path,
			strings.NewReader(`{"ip_address":"203.0.113.9"}`))
		rr := httptest.NewRecorder()
		h.handleSessionReevaluate(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("%s: got %d want 404 (#423)", path, rr.Code)
		}
	}
}
