package server

// (#862 R62) companion pin: token-families is security telemetry (the
// rotation chain carries token_id/rotated_to/theft_detected and the store
// has no tenant filter) - it must stay admin-gated and answer an honest
// 404 for unknown IDs, never the retired fabricated "empty family" 200.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleTokenFamily_AdminGate_R862(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/token-families/some-id", nil)
	w := httptest.NewRecorder()
	handleTokenFamily(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ungated caller must get 403, got %d", w.Code)
	}

	req.Header.Set("X-Scopes", "openid profile") // authenticated but not admin
	w = httptest.NewRecorder()
	handleTokenFamily(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin scopes must get 403, got %d", w.Code)
	}
}

func TestHandleTokenFamily_UnknownIDHonest404_R862(t *testing.T) {
	for _, scope := range []string{"tenant:admin", "platform:admin"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/token-families/00000000-0000-0000-0000-000000000000", nil)
		req.Header.Set("X-Scopes", scope)
		w := httptest.NewRecorder()
		handleTokenFamily(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("scope=%s: unknown family ID must 404, got %d (body %s)", scope, w.Code, w.Body.String())
		}
	}
}
