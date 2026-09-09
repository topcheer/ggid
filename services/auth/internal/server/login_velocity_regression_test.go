package server

// (#117 R49) Regression: login-velocity computes from the real login-attempt
// store (was: hardcoded login_count:3 / velocity 72 / is_anomalous:true for
// any user). (#118 R49) Regression: route-permission writes for custom roles
// are honestly rejected (gateway only enforces system roles).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoginVelocity_NoFabricatedSignal(t *testing.T) {
	// authSvc == nil (no store): must return zeroed honest stats, never the
	// old constant "elevated/anomalous" fabrication.
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-velocity?user_id=anybody&window=1h", nil)
	req.Header.Set("X-User-ID", "anybody") // (#451 R239) owner passes the gate
	w := httptest.NewRecorder()
	h.handleLoginVelocity(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["is_anomalous"] != false {
		t.Errorf("is_anomalous without data must be false, got %v (#117)", resp["is_anomalous"])
	}
	if resp["login_count"] != float64(0) {
		t.Errorf("login_count without data must be 0, got %v (#117)", resp["login_count"])
	}
	if resp["velocity_level"] != "normal" {
		t.Errorf("velocity_level without data must be normal, got %v (#117)", resp["velocity_level"])
	}
	// The old fabricated constants must never come back.
	body := w.Body.String()
	for _, fabricated := range []string{"192.168.1.50", "San Francisco"} {
		if strings.Contains(body, fabricated) {
			t.Errorf("fabricated constant %q leaked (#117)", fabricated)
		}
	}
}

// (#168 R67) Regression: window is clamped to (0,168h]. A negative duration
// used to be accepted err-only, putting the cutoff in the FUTURE and
// excluding every real attempt - the anomaly signal silently zeroed.
func TestLoginVelocity_NegativeWindowRejected(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-velocity?user_id=anybody&window=-1h", nil)
	req.Header.Set("X-User-ID", "anybody") // (#451 R239) owner passes the gate
	w := httptest.NewRecorder()
	h.handleLoginVelocity(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["velocity_level"] != "normal" {
		t.Errorf("negative window must fall back to the default window, got %v", resp["velocity_level"])
	}
}
