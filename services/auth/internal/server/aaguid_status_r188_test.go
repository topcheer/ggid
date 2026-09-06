package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (R188 sa-132/sa-134 P2) aaguid POST accepted free-text status: 'Approved'
// (capitalized) was stored with 201 while IsApproved compares == 'approved';
// POST is an upsert so garbage could flip an existing approved row. The
// whitelist must reject non-enum values BEFORE any storage call (rejection
// paths only - the accepted paths need the concrete pg repo).
func TestAddAAGUID_StatusEnumWhitelist(t *testing.T) {
	h := &Handler{}

	cases := []struct {
		name   string
		status string
	}{
		{"capitalized Approved rejected", "Approved"},
		{"garbage rejected", "garbage"},
		{"empty-ish space rejected", " approved"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/webauthn/aaguid",
				strings.NewReader(`{"aaguid":"`+uuid.New().String()+`","status":"`+c.status+`"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.addAAGUID(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%q: got %d, want 400 (body %s)", c.status, w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "status must be") {
				t.Fatalf("error must name the enum, body: %s", w.Body.String())
			}
		})
	}
}
