package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#451 R239 sa-108) the user-scoped security signal and the per-user risk
// aggregate are gated reads now: non-owner/non-admin 403, admin passes.
func TestLoginVelocity_Gates(t *testing.T) {
	h := &Handler{}
	// another user's id, no admin scope
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-velocity?user_id=someone-else", nil)
	req.Header.Set("X-User-ID", "attacker")
	w := httptest.NewRecorder()
	h.handleLoginVelocity(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-owner: got %d want 403", w.Code)
	}
	// owner passes (nil authSvc = honest zeroed stats, not 403)
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-velocity?user_id=me", nil)
	req2.Header.Set("X-User-ID", "me")
	w2 := httptest.NewRecorder()
	h.handleLoginVelocity(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("owner: got %d want 200", w2.Code)
	}
}

func TestRiskAggregate_RequiresAdmin(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/risk/aggregate?group_by=user", nil)
	w := httptest.NewRecorder()
	h.handleRiskAggregate(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin: got %d want 403", w.Code)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/risk/aggregate?group_by=user", nil)
	req2.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleRiskAggregate(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("admin: got %d want 200", w2.Code)
	}
}
