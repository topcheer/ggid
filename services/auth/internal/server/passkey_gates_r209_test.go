package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#406 R209) passkey status must be caller-scoped: no X-User-ID -> 403
// (the old optional user_id filter enumerated the whole tenant).
func TestPasskeyStatusCallerScoped(t *testing.T) {
	h := &Handler{}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/passkeys/status", nil)
	req = req.WithContext(ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.New()}))
	rr := httptest.NewRecorder()
	h.handlePasskeyStatus(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("passkey status without caller: got %d want 403 (#406)", rr.Code)
	}
}

// (#406 R209) revoke requires an authenticated caller id (JWT sub); the
// DB UPDATE now carries the user_id predicate.
func TestPasskeyRevokeRequiresCaller(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodDelete,
		"/api/v1/auth/passkeys/"+uuid.New().String(), nil)
	// No Authorization header -> userID empty -> fail-closed before SQL.
	req = req.WithContext(ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.New()}))
	rr := httptest.NewRecorder()
	h.handlePasskeyRevoke(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("passkey revoke without caller id: got %d want 403 (#406)", rr.Code)
	}
}
