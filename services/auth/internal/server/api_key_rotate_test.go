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

func TestAPIKeys_RotateRepoFailureIsInternal(t *testing.T) {
	// (#1006 R80) semantics flip from #68 R32: the repo's Rotate now
	// separates zero rows (not-found/not-rotatable -> 404) from store
	// failure (infra -> 500). A dead store answering 404 told the client
	// the key was GONE while it was still active.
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
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for infra failure on dead store, got %d: %s", w.Code, w.Body.String())
	}
	_ = strings.TrimSpace("")
}
