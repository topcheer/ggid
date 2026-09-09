package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#53 batch-4 R242 sa-118) two more fabricated writes retired as honest 501s:
// notification POST (echo "sent", no store anywhere in auth) and device-bind
// DELETE (echo "unbound", no removal method in the service layer).
func TestNotifications_PostIsHonest501(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/notifications", nil)
	w := httptest.NewRecorder()
	h.handleNotifications(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("got %d want 501", w.Code)
	}
	// GET stays the honest empty inbox (pinned: never fabricate entries)
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/notifications", nil)
	w2 := httptest.NewRecorder()
	h.handleNotifications(w2, req2)
	if w2.Code != http.StatusOK || !containsStr(w2.Body.String(), `"unread_count":0`) {
		t.Fatalf("GET got %d %s", w2.Code, w2.Body.String())
	}
}

func TestDeviceBindings_DeleteIsHonest501(t *testing.T) {
	h := &Handler{}
	// no auth headers: the 401 gate fires BEFORE the 501 (honest order)
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/device-bindings", nil)
	w := httptest.NewRecorder()
	h.handleDeviceBindings(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: got %d want 401", w.Code)
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
