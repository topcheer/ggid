package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#981 R66) pin: except_session_id is optional, but a value that IS
// provided must parse. The old code swallowed the error into uuid.Nil,
// silently flipping "keep this one session" into "revoke everything"
// (session_management.go skips the exemption only for non-Nil except).
func TestForceLogout_GarbageExceptSessionID_R981(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/force-logout",
		strings.NewReader(`{"user_id":"44444444-4444-4444-4444-444444444444","except_session_id":"not-a-uuid"}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.forceLogout(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("garbage except_session_id must 400, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid except_session_id") {
		t.Fatalf("expected 'invalid except_session_id', got %s", w.Body.String())
	}
}
