package router

// (#629 R44) WebAuthn config requested but DB unconfigured: bootstrap must
// fail honest (503) AND roll back the initialized flag so a retry is not
// 409-locked with the config silently lost.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestBootstrap_WebAuthnDBMissing_FlagRolledBack(t *testing.T) {
	quickstartInitialized = false
	gw := &Gateway{} // cfg zero-value: DatabaseURL empty
	os.Setenv("GGID_BOOTSTRAP_TOKEN", "test-boot-token")
	defer os.Unsetenv("GGID_BOOTSTRAP_TOKEN")
	req := httptest.NewRequest("POST", "/api/v1/system/bootstrap",
		strings.NewReader(`{"tenant_name":"T","admin_username":"admin","admin_email":"admin@example.com","admin_password":"Str0ngPass!x","webauthn_rpid":"example.com"}`))
	req.Header.Set("X-Bootstrap-Token", "test-boot-token")
	w := httptest.NewRecorder()
	gw.handleSystemBootstrap(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 honest failure, got %d: %s", w.Code, w.Body.String())
	}
	if quickstartInitialized {
		t.Fatal("initialized flag must be rolled back so bootstrap can be retried (#629)")
	}
	quickstartInitialized = false // restore for other tests
}
