package router

// (#230 R92) regressions: /api/v1/system/bootstrap must not mint a
// platform-admin for unauthenticated non-loopback callers, and the DB
// precheck must fail closed.

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSystemBootstrap_NonLoopbackRefused(t *testing.T) {
	gw := &Gateway{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/bootstrap",
		strings.NewReader(`{"admin_username":"admin","admin_email":"a@b.c","admin_password":"password123"}`))
	req.RemoteAddr = "203.0.113.9:44444" // non-loopback attacker
	w := httptest.NewRecorder()
	gw.handleSystemBootstrap(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#230 non-loopback unauthenticated bootstrap must be 403, got %d", w.Code)
	}
}

func TestSystemBootstrap_TokenGate(t *testing.T) {
	t.Setenv("GGID_BOOTSTRAP_TOKEN", "sekret-install-token")
	gw := &Gateway{}
	body := `{"admin_username":"admin","admin_email":"a@b.c","admin_password":"password123"}`

	// Wrong token: 403 even from loopback.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/bootstrap", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:55555"
	req.Header.Set("X-Bootstrap-Token", "wrong")
	w := httptest.NewRecorder()
	gw.handleSystemBootstrap(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#230 wrong bootstrap token must be 403, got %d", w.Code)
	}

	// Right token passes the gate (then hits the DB-configured 503 path,
	// since the test gateway has no DATABASEURL - proving the gate order).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/system/bootstrap", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:55555"
	req.Header.Set("X-Bootstrap-Token", "sekret-install-token")
	w = httptest.NewRecorder()
	gw.handleSystemBootstrap(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("#230 valid token should proceed to the DB-config check (503 here), got %d", w.Code)
	}
}

func TestSystemBootstrap_LoopbackNoTokenStillGated(t *testing.T) {
	os.Unsetenv("GGID_BOOTSTRAP_TOKEN")
	gw := &Gateway{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/bootstrap",
		strings.NewReader(`{"admin_username":"admin","admin_email":"a@b.c","admin_password":"password123"}`))
	req.RemoteAddr = "127.0.0.1:55555"
	w := httptest.NewRecorder()
	gw.handleSystemBootstrap(w, req)
	// Loopback passes the gate itself; without DATABASEURL the handler must
	// stop at the config check - NOT fall through to creating anything.
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("#230 loopback without token should reach the DB-config 503, got %d", w.Code)
	}
}
