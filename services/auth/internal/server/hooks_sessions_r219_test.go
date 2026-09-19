package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/google/uuid"
)

// (#424 R219) hooks write face requires admin; IDs are capped.
func TestManageHooks_AdminGateAndIDCap(t *testing.T) {
	h := &Handler{hooks: service.NewHookManager()}

	// Non-admin POST -> 403.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/hooks",
		strings.NewReader(`{"id":"h1","url":"https://example.com/cb"}`))
	rr := httptest.NewRecorder()
	h.manageHooks(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("hooks non-admin POST: got %d want 403 (#424)", rr.Code)
	}

	// Admin with oversized ID -> 400.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/hooks",
		strings.NewReader(`{"id":"`+strings.Repeat("h", 129)+`","url":"https://example.com/cb"}`))
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.manageHooks(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("hooks long id: got %d want 400 (#424)", rr.Code)
	}

	// Admin POST passes the gate (201 from RegisterHook).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/hooks",
		strings.NewReader(`{"id":"h1","url":"https://example.com/cb"}`))
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.manageHooks(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("hooks admin POST: got %d want 201 (#424)", rr.Code)
	}

	// Non-admin DELETE -> 403.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/auth/hooks?id=h1", nil)
	rr = httptest.NewRecorder()
	h.manageHooks(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("hooks non-admin DELETE: got %d want 403 (#424)", rr.Code)
	}
}

// (#425 R219) expired PG blocked-IP rows are filtered from GET.
func TestExpiredBlockedIPRow(t *testing.T) {
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	cases := []struct {
		row  map[string]any
		want bool
	}{
		{map[string]any{"expires_at": past}, true},
		{map[string]any{"expires_at": future}, false},
		{map[string]any{"expires_at": "0001-01-01T00:00:00Z"}, false}, // permanent
		{map[string]any{"expires_at": "garbage"}, false},              // unparseable
		{map[string]any{}, false},                                     // absent
	}
	for _, tc := range cases {
		if got := expiredBlockedIPRow(tc.row); got != tc.want {
			t.Fatalf("expiredBlockedIPRow(%v) = %v want %v (#425)", tc.row, got, tc.want)
		}
	}
}

// (#425 R219) sessions DELETE unknown sub-paths 404'd (was 400) after the
// pre-switch identity check. (#925 R48) the identity gate now requires a
// verified JWT (X-User-ID/X-Tenant-ID headers are no longer identity), so
// unauthenticated DELETEs 401 BEFORE the routing contract - the 404-not-400
// contract itself is unchanged post-auth.
func TestSessionsDelete_UnknownSubPath404(t *testing.T) {
	h := &Handler{}
	for _, path := range []string{
		"/api/v1/auth/sessions/",                                  // empty tail
		"/api/v1/auth/sessions/foo/bar",                           // multi-segment
		"/api/v1/auth/sessions/not-a-uuid",                        // non-UUID single segment
		"/api/v1/auth/sessions/" + uuid.New().String() + "/extra", // trailing
	} {
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		req.Header.Set("X-Tenant-ID", uuid.New().String())
		req.Header.Set("X-User-ID", uuid.New().String()) // no longer identity (#925 R48)
		rr := httptest.NewRecorder()
		h.handleSessions(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("DELETE %s: got %d want 401 (#925 identity gate precedes R219 routing)", path, rr.Code)
		}
	}
}
