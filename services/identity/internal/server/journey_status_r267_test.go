package server

// (#476 R267) create arm mirrors the same-file PUT whitelist (R203).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestJourney_CreateStatusWhitelisted(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/journeys",
		strings.NewReader(`{"name":"j","status":"bogus"}`))
	req.Header.Set("X-Scopes", "platform:admin")
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w := httptest.NewRecorder()
	h.handleJourneys(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bogus status: got %d want 400", w.Code)
	}
}
