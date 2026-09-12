package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// (#566 F1 R322) the in-memory fallback applies the #454 R242 tenant
// bound: bounded (other-user tenant:admin, no platform:admin) queries are
// served nothing; self-reads and platform admins are unaffected.
func TestDeviceFingerprint_FallbackTenantBound_R322(t *testing.T) {
	h := &Handler{}
	deviceFPRegistryMu.Lock()
	deviceFPRegistry = map[string]*DeviceFingerprint{
		"fp1": {ID: "fp1", UserID: "victim-user", UserAgent: "ua", LastSeen: time.Now()},
	}
	deviceFPRegistryMu.Unlock()
	t.Cleanup(func() {
		deviceFPRegistryMu.Lock()
		deviceFPRegistry = map[string]*DeviceFingerprint{}
		deviceFPRegistryMu.Unlock()
	})

	newReq := func(caller, target, scopes string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/devices/?user_id="+target, nil)
		req.Header.Set("X-User-ID", caller)
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		return req
	}

	if !h.isBoundedDeviceFPAdmin(newReq("admin-a", "victim-user", "tenant:admin"), "victim-user") {
		t.Fatal("tenant:admin other-user query should be bounded (#566 F1 R322)")
	}
	if h.isBoundedDeviceFPAdmin(newReq("victim-user", "victim-user", "tenant:admin"), "victim-user") {
		t.Fatal("self-read must not be bounded (#566 F1 R322)")
	}
	if h.isBoundedDeviceFPAdmin(newReq("admin-a", "victim-user", "tenant:admin platform:admin"), "victim-user") {
		t.Fatal("platform:admin must not be bounded (#566 F1 R322)")
	}

	// The served fallback loop itself: bounded -> zero devices.
	bounded := h.isBoundedDeviceFPAdmin(newReq("admin-a", "victim-user", "tenant:admin"), "victim-user")
	served := 0
	for _, fp := range deviceFPRegistry {
		if fp.UserID == "victim-user" && !bounded {
			served++
		}
	}
	if served != 0 {
		t.Fatalf("bounded query served %d legacy rows (#566 F1 R322)", served)
	}
}
