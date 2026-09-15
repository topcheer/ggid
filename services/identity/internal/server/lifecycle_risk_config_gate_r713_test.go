package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#713 R74 sa-39 P1-1) regression pin: the two echo-only identity config
// faces (user-lifecycle, risk-scoring) were PUT-able by ANY authenticated
// user with zero validation. Canon: whole-handler platformAdminScope gate
// (deprovisioning #95 R42) + PUT field bounds.

func TestUserLifecycleConfigGateAndBounds_R713(t *testing.T) {
	h := &HTTPHandler{}

	// PUT without platform:admin scope -> 403.
	body, _ := json.Marshal(map[string]any{"auto_deactivate_after_days": 180})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/identity/user-lifecycle/config", bytes.NewBuffer(body))
	rec := httptest.NewRecorder()
	h.handleUserLifecycleConfig(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no-scope PUT: want 403, got %d", rec.Code)
	}

	// GET without scope is gated too (whole-handler canon).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/identity/user-lifecycle/config", nil)
	rec = httptest.NewRecorder()
	h.handleUserLifecycleConfig(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no-scope GET: want 403, got %d", rec.Code)
	}

	// Valid body with platform:admin -> 200 updated.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/identity/user-lifecycle/config", bytes.NewBuffer(body))
	req.Header.Set("X-Scopes", "platform:admin")
	rec = httptest.NewRecorder()
	h.handleUserLifecycleConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin PUT valid: want 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("admin PUT valid: bad json: %v", err)
	}
	if resp["status"] != "updated" {
		t.Fatalf("admin PUT valid: status=%v", resp["status"])
	}

	// Negative days -> 400 (previously answered "updated").
	bad, _ := json.Marshal(map[string]any{"auto_deactivate_after_days": -7})
	req = httptest.NewRequest(http.MethodPut, "/api/v1/identity/user-lifecycle/config", bytes.NewBuffer(bad))
	req.Header.Set("X-Scopes", "platform:admin")
	rec = httptest.NewRecorder()
	h.handleUserLifecycleConfig(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("admin PUT negative days: want 400, got %d", rec.Code)
	}

	// Oversized rule entry -> 400.
	badRules, _ := json.Marshal(map[string]any{
		"dormant_detection_rules": []string{string(bytes.Repeat([]byte("x"), 65))},
	})
	req = httptest.NewRequest(http.MethodPut, "/api/v1/identity/user-lifecycle/config", bytes.NewBuffer(badRules))
	req.Header.Set("X-Scopes", "platform:admin")
	rec = httptest.NewRecorder()
	h.handleUserLifecycleConfig(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("admin PUT oversized rule: want 400, got %d", rec.Code)
	}
}

func TestRiskScoringConfigGateAndBounds_R713(t *testing.T) {
	h := &HTTPHandler{}

	// PUT without scope -> 403.
	body, _ := json.Marshal(map[string]any{"weights": map[string]float64{"a": 0.5}})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/identity/risk-scoring/config", bytes.NewBuffer(body))
	rec := httptest.NewRecorder()
	h.handleIdentityRiskScoringConfig(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no-scope PUT: want 403, got %d", rec.Code)
	}

	// Valid body with platform:admin -> 200 updated.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/identity/risk-scoring/config", bytes.NewBuffer(body))
	req.Header.Set("X-Scopes", "platform:admin")
	rec = httptest.NewRecorder()
	h.handleIdentityRiskScoringConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin PUT valid: want 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Weight outside 0..1 -> 400 (previously answered "updated").
	bad, _ := json.Marshal(map[string]any{"weights": map[string]float64{"a": 1.5}})
	req = httptest.NewRequest(http.MethodPut, "/api/v1/identity/risk-scoring/config", bytes.NewBuffer(bad))
	req.Header.Set("X-Scopes", "platform:admin")
	rec = httptest.NewRecorder()
	h.handleIdentityRiskScoringConfig(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("admin PUT weight 1.5: want 400, got %d", rec.Code)
	}

	// Threshold outside 0..1 -> 400.
	badThr, _ := json.Marshal(map[string]any{"thresholds": map[string]float64{"low": -0.1}})
	req = httptest.NewRequest(http.MethodPut, "/api/v1/identity/risk-scoring/config", bytes.NewBuffer(badThr))
	req.Header.Set("X-Scopes", "platform:admin")
	rec = httptest.NewRecorder()
	h.handleIdentityRiskScoringConfig(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("admin PUT threshold -0.1: want 400, got %d", rec.Code)
	}
}
