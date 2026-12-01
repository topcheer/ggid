package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#323 R136 follow-up) The in-memory flag must not 409-lock bootstrap on its
// own. On the cluster the flag was set by a bootstrap that completed, then the
// granted admin vanished (tenant=1, users=0); every later bootstrap returned
// 409 "already initialized" straight from the flag until the process
// restarted. With no DB configured the handler must surface the honest 503
// from the DB path, never the flag's 409.
func TestBootstrap_InitializedFlagDoesNotShortCircuitDBCheck(t *testing.T) {
	t.Setenv("GGID_BOOTSTRAP_TOKEN", "") // exercise the loopback gate
	quickstartMu.Lock()
	quickstartInitialized = true
	quickstartMu.Unlock()
	t.Cleanup(func() {
		quickstartMu.Lock()
		quickstartInitialized = false
		quickstartMu.Unlock()
	})

	gw := &Gateway{} // cfg nil: DatabaseURL empty -> honest 503, never a flag 409
	body := `{"admin_username":"admin","admin_email":"admin@example.com","admin_password":"StrongPass1!","tenant_name":"T"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/bootstrap", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:4000"
	w := httptest.NewRecorder()
	gw.handleSystemBootstrap(w, req)

	if w.Code == http.StatusConflict {
		t.Fatalf("in-memory flag must not short-circuit bootstrap with 409 (#323): %s", w.Body.String())
	}
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "database not configured") {
		t.Fatalf("expected 503 database-not-configured from the DB path, got %d: %s", w.Code, w.Body.String())
	}
}

// (#323 R136 follow-up) A failed state probe must never report initialized
// nor poison the positive cache: /system/status is unauthenticated and the
// auth-guard routes `initialized:false` to /setup, so a false positive here
// hides the bootstrap resume path.
func TestSystemStatus_ProbeFailureKeepsCachedState(t *testing.T) {
	quickstartMu.Lock()
	quickstartInitialized = false
	quickstartMu.Unlock()
	t.Cleanup(func() {
		quickstartMu.Lock()
		quickstartInitialized = false
		quickstartMu.Unlock()
	})

	gw := &Gateway{} // cfg nil: probe fails (no DSN)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/status", nil)
	w := httptest.NewRecorder()
	gw.handleSystemStatus(w, req)

	var status SystemStatus
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Initialized {
		t.Fatal("a failed probe must not report initialized")
	}
	quickstartMu.RLock()
	flag := quickstartInitialized
	quickstartMu.RUnlock()
	if flag {
		t.Fatal("a failed probe must not set the initialized cache")
	}
}
