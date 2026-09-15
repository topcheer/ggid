package server

// (R483 sa-53 F1) the bare /api/v1/auth/lockout-policy face escaped BOTH
// gate rounds (#719 R76 gated only the /config twin; sa-49 F1 fixed only
// the password-policy bare twins). Global lockout policy is
// attacker-relevant: max_attempts=100 relaxes bruteforce defenses,
// max_attempts=1 + 167h lock enables mass-lockout DoS.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLockoutPolicy_AdminGate_R483(t *testing.T) {
	s := &Handler{}
	// no scope -> 403 on every method (gate fires before method dispatch)
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodPost} {
		if rr := r719Call(t, s.lockoutPolicy, m, "", ""); rr.Code != http.StatusForbidden {
			t.Fatalf("%s without scope must 403, got %d", m, rr.Code)
		}
	}
	// tenant (non-admin) scope -> still 403
	if rr := r719Call(t, s.lockoutPolicy, http.MethodPut, "tenant:admin", `{"max_attempts":50}`); rr.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin must not pass the platform gate, got %d", rr.Code)
	}
	// platform:admin passes the gate (decode path reached - malformed JSON
	// yields 400, proving the request reached the body decoder, not the gate)
	if rr := r719Call(t, s.lockoutPolicy, http.MethodPut, "platform:admin", `not-json`); rr.Code != http.StatusBadRequest {
		t.Fatalf("platform:admin must reach the decoder (400 on bad JSON), got %d", rr.Code)
	}
}

// (R483 sa-53 F2) same-tenant BOLA pin: query user_id must not override the
// gateway-injected X-User-ID identity for non-admin callers.
func TestPasswordHistory_QueryUserIDSpoof_R483(t *testing.T) {
	s := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/password-history?user_id=11111111-1111-1111-1111-111111111111", nil)
	req.Header.Set("X-Scopes", "tenant:viewer")
	req.Header.Set("X-User-ID", "22222222-2222-2222-2222-222222222222")
	rr := httptest.NewRecorder()
	s.passwordHistory(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("spoofed user_id must 403 for non-admin, got %d: %s", rr.Code, rr.Body.String())
	}
	// admin scope may query any user (no 403 from the ownership check)
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/password-history?user_id=11111111-1111-1111-1111-111111111111", nil)
	req2.Header.Set("X-Scopes", "platform:admin")
	req2.Header.Set("X-User-ID", "22222222-2222-2222-2222-222222222222")
	rr2 := httptest.NewRecorder()
	s.passwordHistory(rr2, req2)
	if rr2.Code == http.StatusForbidden {
		t.Fatalf("platform:admin must not hit the ownership check, got 403")
	}
}

// (R484 sa-57) bare password-policy blacklist bounds pin - the /config twin
// had ≤256×1-128 since R76 but this face passed the slice through unvalidated.
func TestPasswordPolicy_BlacklistBounds_R484(t *testing.T) {
	s := &Handler{}
	put := func(body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/password-policy", strings.NewReader(body))
		req.Header.Set("X-Scopes", "platform:admin")
		rr := httptest.NewRecorder()
		s.passwordPolicy(rr, req)
		return rr.Code
	}
	many := `{"blacklist":[` + strings.Repeat(`"pw",`, 257) + `"pw"]}`
	if c := put(many); c != http.StatusBadRequest {
		t.Fatalf("257 blacklist entries must 400, got %d", c)
	}
	if c := put(`{"blacklist":["` + strings.Repeat("x", 129) + `"]}`); c != http.StatusBadRequest {
		t.Fatalf("129-char entry must 400, got %d", c)
	}
	// both bounds fire BEFORE h.authSvc is touched, so a nil-service
	// Handler reaching 400 here proves the validator (not a later stage)
	// rejected the payload.
}
