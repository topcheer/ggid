package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#419 R216) the three body-keyed stores get key validation + admin gates.
func TestStoreJSONFamily_GatesAndValidation(t *testing.T) {
	h := &Handler{}

	// credential-stuffing: invalid IP -> 400; valid IP without admin -> 403.
	for _, tc := range []struct {
		ip     string
		scopes string
		want   int
	}{{"not-an-ip", "", http.StatusBadRequest},
		{"203.0.113.9", "", http.StatusForbidden},
		{"203.0.113.9", "tenant:admin", -1}} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/credential-stuffing/block",
			strings.NewReader(`{"ip":"`+tc.ip+`","duration":"1h"}`))
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		h.handleCredentialStuffing(rr, req)
		if tc.want != -1 && rr.Code != tc.want {
			t.Fatalf("stuffing ip=%q scopes=%q: got %d want %d (#419)", tc.ip, tc.scopes, rr.Code, tc.want)
		}
	}

	// session-limit: invalid uuid -> 400; valid without admin -> 403.
	for _, tc := range []struct {
		uid    string
		scopes string
		want   int
	}{{"attacker-chosen-arbitrary-string", "", http.StatusBadRequest},
		{"11111111-1111-1111-1111-111111111111", "", http.StatusForbidden},
		{"11111111-1111-1111-1111-111111111111", "tenant:admin", -1}} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/enforce-limit",
			strings.NewReader(`{"user_id":"`+tc.uid+`","max_sessions":3}`))
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		h.handleSessionLimit(rr, req)
		if tc.want != -1 && rr.Code != tc.want {
			t.Fatalf("session-limit uid=%q scopes=%q: got %d want %d (#419)", tc.uid, tc.scopes, rr.Code, tc.want)
		}
	}

	// session-anomaly: oversized session_id -> 400; non-admin -> 403.
	long := strings.Repeat("s", 129)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/anomaly",
		strings.NewReader(`{"session_id":"`+long+`"}`))
	rr := httptest.NewRecorder()
	h.handleSessionAnomalyScore(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("anomaly long session_id: got %d want 400 (#419)", rr.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/anomaly",
		strings.NewReader(`{"session_id":"sess-1","ip_history":["203.0.113.9"]}`))
	rr = httptest.NewRecorder()
	h.handleSessionAnomalyScore(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("anomaly non-admin: got %d want 403 (#419)", rr.Code)
	}
}
