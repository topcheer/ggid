package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#417 R215) adaptive-mfa evaluate: owner-or-admin gate + user_id cap.
func TestAdaptiveMFA_GateAndCap(t *testing.T) {
	h := &Handler{}
	uuidHdr := "11111111-1111-1111-1111-111111111111"

	// (#458 R246) no verified token -> 401 FIRST (claims precede
	// authorization; X-User-ID alone is not identity anymore).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/adaptive-mfa/evaluate",
		strings.NewReader(`{"risk_score":45,"user_id":"someone-else"}`))
	req.Header.Set("X-User-ID", uuidHdr)
	rr := httptest.NewRecorder()
	h.handleAdaptiveMFA(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("no-token must be 401, got %d (#458)", rr.Code)
	}

	// (#458) cap still enforced, now AFTER auth: no token -> 401 before cap.
	long := strings.Repeat("a", 65)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/adaptive-mfa/evaluate",
		strings.NewReader(`{"risk_score":45,"user_id":"`+long+`"}`))
	req.Header.Set("X-User-ID", long)
	rr = httptest.NewRecorder()
	h.handleAdaptiveMFA(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("over-length user_id without token: got %d want 401 (#458)", rr.Code)
	}

	// Admin evaluates for another user.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/adaptive-mfa/evaluate",
		strings.NewReader(`{"risk_score":45,"user_id":"someone-else"}`))
	req.Header.Set("X-User-ID", uuidHdr)
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleAdaptiveMFA(rr, req)
	if rr.Code == http.StatusForbidden || rr.Code == http.StatusBadRequest {
		t.Fatalf("admin must pass gate, got %d: %s (#417)", rr.Code, rr.Body.String())
	}
}
