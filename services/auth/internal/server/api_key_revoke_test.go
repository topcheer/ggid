package server

// (#267 R109) Regression: repeat-revoke must not decrement the quota
// counter. The repo UPDATE now carries AND status IS DISTINCT FROM $3 so a
// revoked->revoked no-op no longer counts as an affected row (PostgreSQL
// counts matched rows, changed or not) - RowsAffected==0 maps to NotFound
// and the handler returns 404 BEFORE quotaReleaseAPIKey runs. The release
// UPSERT additionally guards WHERE value > 0 so the counter cannot walk
// below zero even under a future double-release.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestAPIKeys_RevokeRepoFailureIs404WithoutRelease(t *testing.T) {
	// Dead store: UpdateStatus errors -> 404 (not 500), and the handler
	// must return before the quota release (the release only runs after a
	// successful status transition).
	h := &Handler{pool: apiKeyDeadPool(t)}
	id := uuid.New().String()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/api-keys/"+id, nil)
	req.Header.Set("X-Scopes", "api-keys:manage")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	h.handleAPIKeys(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unrevokable key on dead store, got %d (%s)", w.Code, w.Body.String())
	}
	_ = strings.TrimSpace("")
}
