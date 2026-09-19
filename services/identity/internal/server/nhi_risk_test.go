package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

// Test 1: Risk evaluation with no baseline → score 20 (new NHI).
func TestNHIRisk_NoBaseline(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	nhiID := uuid.New()

	score := engine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID:        nhiID.String(),
		Endpoint:     "/api/v1/users",
		CallsPerHour: 5,
		IP:           "10.0.0.1",
		Hour:         14,
	})

	if score.Score != 20 {
		t.Errorf("expected score 20 for new NHI, got %d", score.Score)
	}
	if score.Level != "low" {
		t.Errorf("expected level=low, got %s", score.Level)
	}
}

// Test 2: Frequency spike detection — 10x normal → high score.
func TestNHIRisk_FrequencySpike(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	nhiID := uuid.New()
	nhiStr := nhiID.String()

	// Establish baseline: 10 calls/hour to /api/v1/users.
	for i := 0; i < 10; i++ {
		engine.RecordBaseline(nhiStr, "/api/v1/users", 10, "10.0.0.1", 14)
	}

	// Evaluate with 100 calls/hour (10x spike).
	score := engine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID:        nhiStr,
		Endpoint:     "/api/v1/users",
		CallsPerHour: 100,
		IP:           "10.0.0.1",
		Hour:         14,
	})

	if score.Score < 25 {
		t.Errorf("expected score >=25 for frequency spike, got %d", score.Score)
	}
	signals := score.Signals
	if signals["frequency_spike"] != true {
		t.Error("expected frequency_spike signal")
	}
}

// Test 3: New endpoint detection — unknown API → score increase.
func TestNHIRisk_NewEndpoint(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	nhiID := uuid.New()
	nhiStr := nhiID.String()

	// Baseline only on /api/v1/users.
	engine.RecordBaseline(nhiStr, "/api/v1/users", 10, "10.0.0.1", 14)

	// Access a new endpoint.
	score := engine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID:        nhiStr,
		Endpoint:     "/api/v1/admin/delete",
		CallsPerHour: 10,
		IP:           "10.0.0.1",
		Hour:         14,
	})

	if score.Score < 20 {
		t.Errorf("expected score >=20 for new endpoint, got %d", score.Score)
	}
}

// Test 4: Off-hours access detection → score increase.
func TestNHIRisk_OffHoursAccess(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	nhiID := uuid.New()
	nhiStr := nhiID.String()

	// Baseline at hour 14 (2pm).
	engine.RecordBaseline(nhiStr, "/api/v1/users", 10, "10.0.0.1", 14)

	// Access at 3am.
	score := engine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID:        nhiStr,
		Endpoint:     "/api/v1/users",
		CallsPerHour: 10,
		IP:           "10.0.0.1",
		Hour:         3,
	})

	if score.Score < 15 {
		t.Errorf("expected score >=15 for off-hours access, got %d", score.Score)
	}
}

// Test 5: New IP detection → score increase.
func TestNHIRisk_NewIP(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	nhiID := uuid.New()
	nhiStr := nhiID.String()

	// Baseline from 10.0.0.1.
	engine.RecordBaseline(nhiStr, "/api/v1/users", 10, "10.0.0.1", 14)

	// Access from new IP.
	score := engine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID:        nhiStr,
		Endpoint:     "/api/v1/users",
		CallsPerHour: 10,
		IP:           "203.0.113.99",
		Hour:         14,
	})

	if score.Score < 10 {
		t.Errorf("expected score >=10 for new IP, got %d", score.Score)
	}
}

// Test 6: Multiple anomalies combined → high or critical risk.
func TestNHIRisk_AllAnomalies(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	nhiID := uuid.New()
	nhiStr := nhiID.String()

	// Normal baseline on same endpoint.
	engine.RecordBaseline(nhiStr, "/api/v1/users", 10, "10.0.0.1", 14)

	// Frequency spike on known endpoint + off-hours + new IP.
	score := engine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID:        nhiStr,
		Endpoint:     "/api/v1/users", // same endpoint → frequency spike triggers
		CallsPerHour: 200,             // 20x spike
		IP:           "203.0.113.99",  // new IP
		Hour:         3,               // 3am off-hours
	})

	// spike(30) + new_ip(15) + off_hours(20) = 65 → high
	if score.Level != "high" && score.Level != "critical" {
		t.Errorf("expected high/critical for multiple anomalies, got %s (score=%d)", score.Level, score.Score)
	}
	if score.Score < 50 {
		t.Errorf("expected score >=50, got %d", score.Score)
	}
}

// Test 7: ListHighRisk returns only high-risk NHIs.
func TestNHIRisk_ListHighRisk(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	nhi1 := uuid.New()
	nhi2 := uuid.New()

	// nhi1 gets critical score (no baseline → 20, won't be in high risk).
	engine.EvaluateRisk(nhi1, CurrentActivity{
		NHIID: nhi1.String(), Endpoint: "/test", CallsPerHour: 1, IP: "1.1.1.1", Hour: 3,
	})

	// nhi2 gets high score.
	engine.RecordBaseline(nhi2.String(), "/api/v1/users", 10, "10.0.0.1", 14)
	engine.EvaluateRisk(nhi2, CurrentActivity{
		NHIID: nhi2.String(), Endpoint: "/unknown", CallsPerHour: 500, IP: "9.9.9.9", Hour: 3,
	})

	high := engine.ListHighRisk(50)
	if len(high) == 0 {
		t.Error("expected at least 1 high-risk NHI")
	}
}

// Test 8: POST /risk/scan — endpoint returns risk score.
func TestNHIRisk_ScanEndpoint(t *testing.T) {
	h := &HTTPHandler{
		nhiRiskEngine: func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }(),
	}
	nhiID := uuid.New()

	body := `{"nhi_id":"` + nhiID.String() + `","endpoint":"/api/v1/users","calls_per_hour":10,"ip":"10.0.0.1","hour":14}`
	// (#458 R247) WRITE binding: with no identity store to verify ownership,
	// a tenant:admin gets 403 (zero-attribution engine writes are
	// platform-only); platform:admin scans unbound.
	reqT := httptest.NewRequest("POST", "/api/v1/identity/nhi/risk/scan", bytes.NewBufferString(body))
	reqT.Header.Set("X-Scopes", "tenant:admin") // (#303 R124) risk handler is admin-gated now
	reqT = reqT.WithContext(ggidtenant.WithContext(reqT.Context(),
		&ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")}))
	wT := httptest.NewRecorder()
	h.handleNHIRisk(wT, reqT)
	if wT.Code != http.StatusForbidden {
		t.Fatalf("tenant:admin scan without identity store: expected 403, got %d: %s", wT.Code, wT.Body.String())
	}

	req := httptest.NewRequest("POST", "/api/v1/identity/nhi/risk/scan", bytes.NewBufferString(body))
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()

	h.handleNHIRisk(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var score NHIRiskScore
	if err := json.Unmarshal(w.Body.Bytes(), &score); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if score.Score < 0 || score.Score > 100 {
		t.Errorf("score out of range: %d", score.Score)
	}
}

// Test 9: GET /risk-alerts — returns empty list initially.
func TestNHIRisk_AlertsEndpoint(t *testing.T) {
	h := &HTTPHandler{
		nhiRiskEngine: func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }(),
	}

	// (#894 R31) tenant context required like the rest of the family.
	req := httptest.NewRequest("GET", "/api/v1/identity/nhi/risk-alerts", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // (#303 R124) risk handler is admin-gated now
	req = req.WithContext(ggidtenant.WithContext(req.Context(),
		&ggidtenant.Context{TenantID: uuid.New()}))
	w := httptest.NewRecorder()

	h.handleNHIRisk(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// (#894 R31) missing tenant context is a 400 now (was a 200 empty
	// body that hid assembly faults as "no alerts").
	noTC := httptest.NewRequest("GET", "/api/v1/identity/nhi/risk-alerts", nil)
	noTC.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleNHIRisk(w2, noTC)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without tenant context, got %d: %s", w2.Code, w2.Body.String())
	}
}

// Test 10: POST /risk/scan with invalid NHI ID → 400.
func TestNHIRisk_ScanInvalidID(t *testing.T) {
	h := &HTTPHandler{
		nhiRiskEngine: func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }(),
	}

	body := `{"nhi_id":"not-a-uuid"}`
	req := httptest.NewRequest("POST", "/api/v1/identity/nhi/risk/scan", bytes.NewBufferString(body))
	req.Header.Set("X-Scopes", "tenant:admin") // (#303 R124) risk handler is admin-gated now
	w := httptest.NewRecorder()

	h.handleNHIRisk(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// Test 11: GET /:id/risk — returns score after evaluation.
func TestNHIRisk_GetRiskEndpoint(t *testing.T) {
	h := &HTTPHandler{
		nhiRiskEngine: func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }(),
	}
	nhiID := uuid.New()

	// First scan to create a score.
	h.nhiRiskEngine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID: nhiID.String(), Endpoint: "/test", CallsPerHour: 5, IP: "1.2.3.4", Hour: 14,
	})

	// (#458 R247) the read is tenant-bound now: tenant ctx required, and a
	// tenant:admin over a zero-attribution in-mem engine gets the honest
	// no-data view (platform admin would see the engine score).
	req := httptest.NewRequest("GET", "/api/v1/identity/nhi/"+nhiID.String()+"/risk", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // (#303 R124) risk handler is admin-gated now
	req = req.WithContext(ggidtenant.WithContext(req.Context(),
		&ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")}))
	w := httptest.NewRecorder()
	h.handleNHIRisk(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("tenant:admin no-data view must be 200, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "no risk") {
		t.Fatalf("expected honest no-data view for tenant:admin over unattributed engine, got %s", w.Body.String())
	}

	// platform:admin still reads the engine score (unbound fallback).
	reqP := httptest.NewRequest("GET", "/api/v1/identity/nhi/"+nhiID.String()+"/risk", nil)
	reqP.Header.Set("X-Scopes", "platform:admin")
	reqP = reqP.WithContext(ggidtenant.WithContext(reqP.Context(),
		&ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")}))
	wP := httptest.NewRecorder()
	h.handleNHIRisk(wP, reqP)
	if wP.Code != http.StatusOK {
		t.Fatalf("platform read: got %d: %s", wP.Code, wP.Body.String())
	}
	var ps NHIRiskScore
	if err := json.Unmarshal(wP.Body.Bytes(), &ps); err != nil || ps.NHIID != nhiID {
		t.Fatalf("platform read must return the engine score, got %s err=%v", wP.Body.String(), err)
	}
}

// Test 12: Critical risk triggers SOAR signal.
func TestNHIRisk_SOARTrigger(t *testing.T) {
	h := &HTTPHandler{
		nhiRiskEngine: func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }(),
	}
	nhiID := uuid.New()
	nhiStr := nhiID.String()

	// Create baseline, then trigger all anomalies.
	h.nhiRiskEngine.RecordBaseline(nhiStr, "/api/v1/users", 10, "10.0.0.1", 14)

	body := `{"nhi_id":"` + nhiStr + `","endpoint":"/new","calls_per_hour":500,"ip":"9.9.9.9","hour":3}`
	req := httptest.NewRequest("POST", "/api/v1/identity/nhi/risk/scan", bytes.NewBufferString(body))
	req.Header.Set("X-Scopes", "tenant:admin") // (#303 R124) risk handler is admin-gated now
	w := httptest.NewRecorder()

	h.handleNHIRisk(w, req)

	var score NHIRiskScore
	if err := json.Unmarshal(w.Body.Bytes(), &score); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if score.Score >= 70 {
		// (#299 R122) honest signal: automated SOAR is NOT implemented, so
		// the response must say so instead of claiming a revoke+notify that
		// never happens (the old assertion pinned the fabrication).
		soarTriggered, ok := score.Signals["soar_triggered"]
		if !ok || soarTriggered != false {
			t.Error("expected honest soar_triggered=false for critical risk")
		}
		if note, ok := score.Signals["soar_note"].(string); !ok || note == "" {
			t.Error("expected soar_note explaining manual review required")
		}
	}
}

// Test 13: PG repo wiring — engine with nil-pool PG repo behaves like in-memory.
func TestNHIRisk_PGRepoNilPool(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	engine.SetPGRepo(NewNHIRiskPGRepo(nil)) // nil pool = no-op PG

	nhiID := uuid.New()
	engine.RecordBaseline(nhiID.String(), "/api/v1/test", 10, "1.2.3.4", 14)
	score := engine.EvaluateRisk(nhiID, CurrentActivity{
		NHIID:        nhiID.String(),
		Endpoint:     "/api/v1/test",
		CallsPerHour: 10,
		IP:           "1.2.3.4",
		Hour:         14,
	})

	if score == nil {
		t.Fatal("expected score result with PG repo nil pool")
	}
	// GetRiskScore should return from PG first (nil pool falls back to in-memory).
	got := engine.GetRiskScore(nhiID)
	if got == nil {
		t.Fatal("expected non-nil score from GetRiskScore with PG repo")
	}
	// ListHighRisk should work via PG fallback.
	high := engine.ListHighRisk(0)
	if len(high) == 0 {
		t.Error("expected at least 1 result from ListHighRisk")
	}
}

// Test 14: EnsureSchema with PG repo nil pool returns nil.
func TestNHIRisk_PGRepoEnsureSchema(t *testing.T) {
	engine := func() *NHIRiskEngine { e := NewNHIRiskEngine(); e.SetPGRepo(NewNHIRiskPGRepo(nil)); return e }()
	engine.SetPGRepo(NewNHIRiskPGRepo(nil))

	if err := engine.EnsureSchema(context.Background()); err != nil {
		t.Errorf("EnsureSchema with nil pool should return nil, got %v", err)
	}
}

// (#303 R124) regression: the NHI risk scan family must refuse non-admin
// scope (real PG writes behind it).
func TestNHIRisk_NoAdminScope_Forbidden(t *testing.T) {
	h := &HTTPHandler{}
	for _, path := range []string{"/api/v1/identity/nhi/risk/scan", "/api/v1/identity/nhi/risk-alerts"} {
		req := httptest.NewRequest(http.MethodPost, path, nil) // NO scope header - the point of the arm
		w := httptest.NewRecorder()
		h.handleNHIRisk(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: expected 403 without admin scope, got %d", path, w.Code)
		}
	}
}
