package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#395 R203) the CAE trigger PUT must enforce the same required-field
// contract as the create arm: the update used to accept an empty
// event/action and persist dead triggers that never match any event.
func TestCAEUpdateTriggerRequiredFields(t *testing.T) {
	h := &Handler{}
	tc := &tenant.Context{TenantID: uuid.New()}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/auth/cae/triggers?id="+uuid.New().String(),
		strings.NewReader(`{"enabled":false}`))
	req = req.WithContext(tenant.WithContext(req.Context(), tc))
	req.Header.Set("X-Scopes", "tenant:admin") // CAE control surface is admin-only (#309)
	w := httptest.NewRecorder()

	h.handleCAE(w, req) // routed by method+path; PUT /triggers arm
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT trigger without event/action: got %d want 400 (#395)", w.Code)
	}
}
