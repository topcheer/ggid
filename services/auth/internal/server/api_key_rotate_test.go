package server

// (#68 R32) Regression: rotate must not read as generic 500 on a failing
// store, and the management gate stays enforced (R30).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestAPIKeys_RotateRequiresManagementScope(t *testing.T) {
	h := &Handler{pool: apiKeyDeadPool(t)}
	id := uuid.New().String()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys/"+id+"/rotate", nil)
	req.Header.Set("X-Scopes", "users:read")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without api-keys scope, got %d", w.Code)
	}
}

func TestAPIKeys_RotateRepoFailureIsNotFound(t *testing.T) {
	// The repo's Rotate now maps zero rows / store failure to a not-rotatable
	// error and the handler to 404 (previously a dead store surfaced as a
	// generic 500 after generating a secret for nothing).
	h := &Handler{pool: apiKeyDeadPool(t)}
	id := uuid.New().String()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/api-keys/"+id+"/rotate", nil)
	req.Header.Set("X-Scopes", "api-keys:manage")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	if w.Code == http.StatusForbidden {
		t.Fatalf("api-keys scope must pass the gate: %s", w.Body.String())
	}
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unrotatable key on dead store, got %d", w.Code)
	}
	_ = strings.TrimSpace("")
}
