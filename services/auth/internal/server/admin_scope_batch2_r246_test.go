package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#458 R246 batch-2) regression pins: the three CROSS-TENANT sites go
// platform-only; the two ungated GETs get admin gates; adaptive_mfa owner
// identity is claims-only.
func TestBatch2_PlatformOnlySites(t *testing.T) {
	h := &Handler{}
	// session_reevaluate: tenant:admin -> 403, platform:admin passes gate (405/400 next)
	for _, scopes := range []string{"tenant:admin", ""} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/s1/reevaluate", nil)
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		w := httptest.NewRecorder()
		h.handleSessionReevaluate(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("reevaluate scopes=%q: got %d want 403", scopes, w.Code)
		}
	}
	reqP := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/s1/reevaluate", strings.NewReader(`{}`))
	reqP.Header.Set("X-Scopes", "platform:admin")
	wP := httptest.NewRecorder()
	h.handleSessionReevaluate(wP, reqP)
	if wP.Code == http.StatusForbidden {
		t.Error("platform:admin must pass the reevaluate gate")
	}

	// device_trust report: tenant:admin -> 403, platform:admin passes gate
	reqD := httptest.NewRequest(http.MethodPost, "/api/v1/auth/devices/dev1/report", strings.NewReader(`{}`))
	reqD.Header.Set("X-Scopes", "tenant:admin")
	wD := httptest.NewRecorder()
	h.handleDeviceReport(wD, reqD)
	if wD.Code != http.StatusForbidden {
		t.Errorf("device report tenant:admin: got %d want 403", wD.Code)
	}
	reqD2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/devices/dev1/report", strings.NewReader(`{}`))
	reqD2.Header.Set("X-Scopes", "platform:admin")
	wD2 := httptest.NewRecorder()
	h.handleDeviceReport(wD2, reqD2)
	if wD2.Code == http.StatusForbidden {
		t.Error("platform:admin must pass the device report gate")
	}
}

func TestBatch2_UngatedGETsNowGated(t *testing.T) {
	h := &Handler{}
	// session anomaly GET: no scope -> 403
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/sessions/anomaly-score?session_id=s1", nil)
	w := httptest.NewRecorder()
	h.handleSessionAnomalyScore(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("anomaly GET unscoped: got %d want 403", w.Code)
	}
	// credential stuffing GET: no scope -> 403
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/credential-stuffing/status", nil)
	w2 := httptest.NewRecorder()
	h.handleCredentialStuffing(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("stuffing GET unscoped: got %d want 403", w2.Code)
	}
}

func TestAdaptiveMFA_OwnerIdentityFromClaims(t *testing.T) {
	h := &Handler{}
	// spoofed X-User-ID + no token: 401 (header is not identity anymore)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/adaptive-mfa/evaluate",
		strings.NewReader(`{"user_id":"00000000-0000-0000-0000-000000000099","risk_score":10}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000099")
	w := httptest.NewRecorder()
	h.handleAdaptiveMFA(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed evaluate: got %d want 401", w.Code)
	}
}

func TestCredentialStuffingStats_Gated(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/credential-stuffing-stats", nil)
	w := httptest.NewRecorder()
	h.handleCredentialStuffingStats(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("stats GET unscoped: got %d want 403", w.Code)
	}
}
