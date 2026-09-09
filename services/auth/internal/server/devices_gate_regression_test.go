package server

// (#182 R72) Regression pins: trusted-device enumeration is caller-scoped
// for non-admins, DELETE requires ownership, and device bindings are owned
// (bind in caller's name; check/unbind cross-user is 403; entries expire).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func trustedDevicesServer(t *testing.T) (*httptest.Server, *Handler) {
	t.Helper()
	h := &Handler{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/devices/trusted", h.handleTrustedDevices)
	mux.HandleFunc("/api/v1/auth/devices/trusted/", h.handleTrustedDevices)
	mux.HandleFunc("/api/v1/auth/sessions/bind-device", h.handleDeviceBind)
	mux.HandleFunc("/api/v1/auth/sessions/check-device", h.handleDeviceCheck)
	mux.HandleFunc("/api/v1/auth/sessions/unbind-device", h.handleDeviceUnbind)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Cleanup(func() {
		trustedDeviceMu.Lock()
		trustedDevices = make(map[string]*TrustedDevice)
		trustedDeviceMu.Unlock()
		bindingCache.Range(func(k, _ any) bool { bindingCache.Delete(k); return true })
		bindingCacheLen.Store(0)
	})
	return ts, h
}

func seedTrusted(t *testing.T, deviceID, userID string) {
	t.Helper()
	trustedDeviceMu.Lock()
	trustedDevices[deviceID] = &TrustedDevice{DeviceID: deviceID, UserID: userID, TrustedAt: time.Now().UTC()}
	trustedDeviceMu.Unlock()
}

// GET: non-admin sees only their own devices; missing identity is 400.
func TestTrustedDevices_NonAdminScopedToSelf(t *testing.T) {
	ts, _ := trustedDevicesServer(t)
	seedTrusted(t, "dev-u1", "u1")
	seedTrusted(t, "dev-u2", "u2")

	// No identity at all -> 400 (was: all users' devices).
	resp, err := ts.Client().Get(ts.URL + "/api/v1/auth/devices/trusted")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("no X-User-ID: expected 400, got %d", resp.StatusCode)
	}

	// u1 asking for u2's devices -> forced back to own view.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/auth/devices/trusted?user_id=u2", nil)
	req.Header.Set("X-User-ID", "u1")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := make([]byte, 4096)
	n, _ := resp.Body.Read(body)
	page := string(body[:n])
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if strings.Contains(page, "dev-u2") {
		t.Errorf("non-admin response leaked another user's device: %s", page)
	}
	if !strings.Contains(page, "dev-u1") {
		t.Errorf("own device missing from response: %s", page)
	}
}

// DELETE: removing another user's device is 403 for non-admins.
func TestTrustedDevices_DeleteRequiresOwnership(t *testing.T) {
	ts, _ := trustedDevicesServer(t)
	seedTrusted(t, "dev-u2", "u2")

	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/auth/devices/trusted/dev-u2", nil)
	req.Header.Set("X-User-ID", "u1")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-user DELETE: expected 403, got %d", resp.StatusCode)
	}
	trustedDeviceMu.RLock()
	_, still := trustedDevices["dev-u2"]
	trustedDeviceMu.RUnlock()
	if !still {
		t.Fatal("cross-user DELETE actually removed the device")
	}
}

// Device binding trio: bind requires caller identity and records the owner;
// check/unbind by another user is 403.
func TestDeviceBinding_Ownership(t *testing.T) {
	ts, _ := trustedDevicesServer(t)

	// (#458) bind now requires VERIFIED claims: no token (and a spoofable
	// header is not identity anymore) -> 401.
	resp, err := ts.Client().Post(ts.URL+"/api/v1/auth/sessions/bind-device", "application/json",
		strings.NewReader(`{"token_jti":"jti-1","fingerprint":"fp-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("bind without claims: expected 401, got %d", resp.StatusCode)
	}
	spoof, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/sessions/bind-device",
		strings.NewReader(`{"token_jti":"jti-1","fingerprint":"fp-1"}`))
	spoof.Header.Set("X-User-ID", "u1") // header alone must NOT authenticate
	resp2, err2 := ts.Client().Do(spoof)
	if err2 != nil {
		t.Fatal(err2)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("spoofed-header bind: expected 401, got %d", resp2.StatusCode)
	}

	// Seed the binding directly (claims minting needs signing infra; the
	// ownership legs below exercise the check/unbind gates over headers).
	BindDevice("jti-1", "u1", "fp-1", "", "")
	if b, ok := loadBinding("jti-1"); !ok || b.UserID != "u1" {
		t.Fatalf("binding not owned by u1: %+v", b)
	}

	// u2 checks u1's JTI -> 403 (was: leak of fingerprint/IP/UA).
	var req *http.Request
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/sessions/check-device",
		strings.NewReader(`{"token_jti":"jti-1","fingerprint":"fp-1"}`))
	req.Header.Set("X-User-ID", "u2")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-user check: expected 403, got %d", resp.StatusCode)
	}

	// u2 unbinds u1's JTI -> 403 (was: arbitrary delete).
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/sessions/unbind-device",
		strings.NewReader(`{"token_jti":"jti-1"}`))
	req.Header.Set("X-User-ID", "u2")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-user unbind: expected 403, got %d", resp.StatusCode)
	}

	// Owner unbinds -> 200, cache entry gone.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/sessions/unbind-device",
		strings.NewReader(`{"token_jti":"jti-1"}`))
	req.Header.Set("X-User-ID", "u1")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("owner unbind: expected 200, got %d", resp.StatusCode)
	}
	if _, ok := loadBinding("jti-1"); ok {
		t.Error("unbound JTI still cached")
	}
}

// Stale entries are lazily expired instead of honored forever.
func TestDeviceBinding_LazyExpiry(t *testing.T) {
	b := &DeviceBinding{TokenJTI: "jti-old", UserID: "u1", BoundAt: time.Now().Add(-8 * 24 * time.Hour)}
	bindingCache.Store("jti-old", b)
	bindingCacheLen.Add(1)
	if _, ok := loadBinding("jti-old"); ok {
		t.Fatal("8-day-old binding must be expired")
	}
	if v := bindingCacheLen.Load(); v != 0 {
		t.Errorf("expired entry must decrement the counter, got %d", v)
	}
}
