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

// (#321 R138) the gateway mirrors the downstream contracts as 400s naming
// the field BEFORE any DB or upstream call - previously an overlong
// TenantName sailed into a swallowed identity 400 and died as a misleading
// 500, and register rejections were rewrapped as 500 + backend body leak.
func TestSystemBootstrap_ValidationMirrorsDownstream(t *testing.T) {
	os.Unsetenv("GGID_BOOTSTRAP_TOKEN")
	cases := []struct {
		name string
		body string
		want int
	}{
		{"tenant_name over 100 chars", `{"tenant_name":"` + strings.Repeat("x", 101) + `","admin_username":"admin","admin_email":"a@b.c","admin_password":"password123"}`, http.StatusBadRequest},
		{"admin_username under 3", `{"admin_username":"ab","admin_email":"a@b.c","admin_password":"password123"}`, http.StatusBadRequest},
		{"admin_username over 64", `{"admin_username":"` + strings.Repeat("a", 65) + `","admin_email":"a@b.c","admin_password":"password123"}`, http.StatusBadRequest},
		{"admin_username leading special", `{"admin_username":".admin","admin_email":"a@b.c","admin_password":"password123"}`, http.StatusBadRequest},
		{"admin_username trailing special", `{"admin_username":"admin-","admin_email":"a@b.c","admin_password":"password123"}`, http.StatusBadRequest},
		{"admin_email over 255", `{"admin_username":"admin","admin_email":"` + strings.Repeat("a", 252) + `@x.c","admin_password":"password123"}`, http.StatusBadRequest},
		{"password under 8", `{"admin_username":"admin","admin_email":"a@b.c","admin_password":"short"}`, http.StatusBadRequest},
		{"valid payload reaches DB-config 503", `{"admin_username":"admin","admin_email":"a@b.c","admin_password":"password123"}`, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gw := &Gateway{}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/system/bootstrap", strings.NewReader(tc.body))
			req.RemoteAddr = "127.0.0.1:55555" // loopback: passes the gate, must hit validation
			w := httptest.NewRecorder()
			gw.handleSystemBootstrap(w, req)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d (body: %s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

// (#321 R138) gate ordering: the R92 loopback gate fires BEFORE validation -
// a non-loopback caller with an invalid payload gets 403, not 400.
func TestSystemBootstrap_GateBeforeValidation(t *testing.T) {
	os.Unsetenv("GGID_BOOTSTRAP_TOKEN")
	gw := &Gateway{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/bootstrap",
		strings.NewReader(`{"admin_username":"a","admin_email":"a@b.c","admin_password":"password123"}`))
	req.RemoteAddr = "203.0.113.9:44444"
	w := httptest.NewRecorder()
	gw.handleSystemBootstrap(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-loopback must be 403 before validation runs, got %d", w.Code)
	}
}

// (#328 R142) the gcid-console seed must NEVER carry an empty
// redirect_uris list: OAuthClient.ValidateRedirectURI is strict
// exact-membership with no public-client bypass, so an empty list made
// every console authorize/passwordless flow 400 after bootstrap.
func TestBuildConsoleRedirectURIs(t *testing.T) {
	// Explicit absolute URI wins verbatim.
	got := buildConsoleRedirectURIs("https://console.example.com/auth/callback", "gw:8080")
	if len(got) != 1 || got[0] != "https://console.example.com/auth/callback" {
		t.Fatalf("explicit absolute URI must win, got %v", got)
	}
	// Relative/garbage explicit values fall back to Host derivation.
	for _, bad := range []string{"/auth/callback", "ftp://x/cb", "not a uri"} {
		got = buildConsoleRedirectURIs(bad, "iam.example.com")
		if len(got) != 2 || got[0] != "https://iam.example.com/auth/callback" || got[1] != "http://iam.example.com/auth/callback" {
			t.Fatalf("bad explicit %q must fall back to host derivation, got %v", bad, got)
		}
	}
	// Empty explicit + empty host still yields non-empty, never the dead [].
	got = buildConsoleRedirectURIs("", "")
	if len(got) == 0 {
		t.Fatal("derived list must never be empty (empty list = 100% dead authorize)")
	}
	if got[0] != "https://localhost/auth/callback" {
		t.Fatalf("empty host should default to localhost, got %v", got)
	}
	// The console's runtime shape (<origin>/auth/callback) must be an exact
	// member of the derived list - replicating the domain model's
	// ValidateRedirectURI loop (exact-membership; oauth's internal package
	// cannot be imported from the gateway tree).
	derived := buildConsoleRedirectURIs("", "iam.example.com")
	contains := func(uri string) bool {
		for _, r := range derived {
			if r == uri {
				return true
			}
		}
		return false
	}
	if !contains("https://iam.example.com/auth/callback") {
		t.Fatal("derived list must contain the console callback exactly")
	}
	if contains("https://evil.example.com/auth/callback") {
		t.Fatal("exact-membership must reject an unregistered host")
	}
}
