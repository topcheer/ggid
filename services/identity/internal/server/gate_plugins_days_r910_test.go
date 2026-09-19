package server

// (#910/#911 R42 sa-44 note 1) extra pins: the platform-admin gate also
// applies to the GET list branch of the plugins route, and the cleanup
// days validation bounds (1..3650) stay enforced ahead of the honest 501.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR911_PluginsGetGateAndDaysBounds(t *testing.T) {
	h := &HTTPHandler{}

	// GET list without scope: 403 (the gate covers the read branch too).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/plugins", nil)
	w := httptest.NewRecorder()
	h.handlePluginsRoute(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("plugins GET without scope: want 403, got %d", w.Code)
	}

	// GET list with scope: honest empty 200.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/plugins", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w = httptest.NewRecorder()
	h.handlePluginsRoute(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("plugins GET with scope: want 200, got %d body=%s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, "count") {
		t.Errorf("plugins GET: want empty list shape, got %s", body)
	}

	// days bounds stay validated ahead of the 501.
	for _, days := range []string{"0", "3661", "abc"} {
		req = httptest.NewRequest(http.MethodPost, "/api/v1/users/cleanup-inactive?days="+days, nil)
		req.Header.Set("X-Scopes", "platform:admin")
		w = httptest.NewRecorder()
		h.handleCleanupInactive(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("cleanup days=%s: want 400, got %d", days, w.Code)
		}
	}
}

// strings.Contains covers the shape check inline.
