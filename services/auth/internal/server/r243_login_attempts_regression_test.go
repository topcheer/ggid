package server

// (#243/#244 R97) regressions: the login-attempts endpoint pair must be
// admin-scope gated and must reject usernames carrying Redis key
// metacharacters (wildcard/colon/namespace shifts).

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestLoginAttemptsReset_NoAdminScopeRejected(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/login-attempts/alice", nil)
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w := httptest.NewRecorder()
	h.handleLoginAttemptsReset(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#243 reset without admin scope must be 403, got %d", w.Code)
	}
}

func TestLoginAttemptsReset_WildcardUsernameRejected(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/login-attempts/*", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w := httptest.NewRecorder()
	h.handleLoginAttemptsReset(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("#243 wildcard username must be 400, got %d", w.Code)
	}
}

func TestLoginAttemptsList_NoAdminScopeRejected(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/login-attempts?username=bob", nil)
	w := httptest.NewRecorder()
	h.loginAttempts(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#244 list without admin scope must be 403, got %d", w.Code)
	}
}
