package server

// (#458 R266) pins for the tightened cross-user arms: breach warnings and
// session anomaly score/report are zero-tenant-attribution stores, so
// tenant:admin must NOT cross user/session boundaries (platform-only),
// matching the biometric/device_binding precedent from R248.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBreachWarnings_PlatformOnlyGate(t *testing.T) {
	h := &Handler{}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/password-breach/warnings?user_id=11111111-1111-1111-1111-111111111111", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleBreachWarnings(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("tenant:admin cross-user: got %d want 403", w.Code)
	}

	reqP := httptest.NewRequest(http.MethodGet, "/api/v1/auth/password-breach/warnings?user_id=11111111-1111-1111-1111-111111111111", nil)
	reqP.Header.Set("X-Scopes", "platform:admin")
	wP := httptest.NewRecorder()
	h.handleBreachWarnings(wP, reqP)
	if wP.Code == http.StatusForbidden {
		t.Errorf("platform:admin: must pass the gate, got 403")
	}
}

func TestSessionAnomaly_PlatformOnlyGate(t *testing.T) {
	h := &Handler{}

	// GET movement history for an arbitrary session.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/sessions/anomaly-score?session_id=s1", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleSessionAnomalyScore(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("tenant:admin cross-session GET: got %d want 403", w.Code)
	}

	// POST report on an arbitrary session.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/anomaly-score", strings.NewReader(`{"session_id":"s1","ip_history":["10.0.0.1"]}`))
	req2.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleSessionAnomalyScore(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("tenant:admin cross-session POST: got %d want 403", w2.Code)
	}

	reqP := httptest.NewRequest(http.MethodGet, "/api/v1/auth/sessions/anomaly-score?session_id=s1", nil)
	reqP.Header.Set("X-Scopes", "platform:admin")
	wP := httptest.NewRecorder()
	h.handleSessionAnomalyScore(wP, reqP)
	if wP.Code == http.StatusForbidden {
		t.Errorf("platform:admin: must pass the gate, got 403")
	}
}
