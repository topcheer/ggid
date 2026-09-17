package router

// (#860/#861 R61) companion pins:
//   - #860: the health endpoints must never fabricate "connected" for
//     infrastructure the health checker does not probe; the aggregate
//     status must follow the probed backends.
//   - #861: the shared spoofable-header strip list must contain the six
//     headers the ZTNA leg previously missed, and stripping must remove
//     them from a real http.Header.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSpoofableIdentityHeaders_SixMissingPinned_R861(t *testing.T) {
	in := map[string]bool{}
	for _, h := range spoofableIdentityHeaders {
		in[h] = true
	}
	for _, h := range []string{
		"X-Impersonated", "X-Tenant-Verified", "X-User-Scopes",
		"X-User-Name", "X-Tier", "X-API-Key",
	} {
		if !in[h] {
			t.Errorf("shared strip list lost %q - the ZTNA leg will forward client forgeries again (#861)", h)
		}
	}
}

func TestStripSpoofableIdentityHeaders_RemovesAll_R861(t *testing.T) {
	h := http.Header{}
	for _, name := range spoofableIdentityHeaders {
		h.Set(name, "client-forged")
	}
	stripSpoofableIdentityHeaders(h)
	for _, name := range spoofableIdentityHeaders {
		if got := h.Get(name); got != "" {
			t.Errorf("%q survived the strip (value %q)", name, got)
		}
	}
}

func TestSystemHealth_NoFabricatedConnected_R860(t *testing.T) {
	gw := &Gateway{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/health", nil)
	w := httptest.NewRecorder()
	gw.handleSystemHealth(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if resp["status"] != "healthy" {
		t.Errorf("nil-checker aggregate should stay healthy, got %v", resp["status"])
	}
	infra, ok := resp["infrastructure"].(map[string]any)
	if !ok {
		t.Fatal("missing infrastructure map")
	}
	for _, comp := range []string{"database", "redis", "nats"} {
		m, ok := infra[comp].(map[string]any)
		if !ok {
			t.Fatalf("infrastructure.%s not a map", comp)
		}
		if m["status"] == "connected" {
			t.Errorf("infrastructure.%s fabricated \"connected\" - checker does not probe it (#860)", comp)
		}
	}
}
