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

	// Non-owner non-admin -> 403.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/adaptive-mfa/evaluate",
		strings.NewReader(`{"risk_score":45,"user_id":"someone-else"}`))
	req.Header.Set("X-User-ID", uuidHdr)
	rr := httptest.NewRecorder()
	h.handleAdaptiveMFA(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-owner must be 403, got %d (#417)", rr.Code)
	}

	// Over-length user_id -> 400 (before any store write).
	long := strings.Repeat("a", 65)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/adaptive-mfa/evaluate",
		strings.NewReader(`{"risk_score":45,"user_id":"`+long+`"}`))
	req.Header.Set("X-User-ID", long)
	rr = httptest.NewRecorder()
	h.handleAdaptiveMFA(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("over-length user_id must be 400, got %d (#417)", rr.Code)
	}

	// Owner passes the gate (nil repo guarded downstream).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/adaptive-mfa/evaluate",
		strings.NewReader(`{"risk_score":45,"user_id":"`+uuidHdr+`"}`))
	req.Header.Set("X-User-ID", uuidHdr)
	rr = httptest.NewRecorder()
	h.handleAdaptiveMFA(rr, req)
	if rr.Code == http.StatusForbidden || rr.Code == http.StatusBadRequest {
		t.Fatalf("owner must pass gate, got %d: %s (#417)", rr.Code, rr.Body.String())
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
