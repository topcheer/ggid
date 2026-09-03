package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// (#262 R106) regression: delegation creation validation - parse errors
// were silently discarded, past/9999 end dates persisted as active-forever,
// DelegatedTo/Scope were free text, and any authenticated user could POST.
func TestDelegationValidation(t *testing.T) {
	h := &HTTPHandler{}
	uid := uuid.New()
	target := uuid.New().String()
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	far := time.Now().Add(365 * 24 * time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)

	cases := []struct {
		name string
		body string
		want int
	}{
		{"valid", `{"delegated_to":"` + target + `","scope":["support"],"end_date":"` + future + `"}`, http.StatusCreated},
		{"no admin scope", `{"delegated_to":"` + target + `","scope":["support"],"end_date":"` + future + `"}`, http.StatusForbidden},
		{"non-uuid delegated_to", `{"delegated_to":"bob@evil","scope":["support"],"end_date":"` + future + `"}`, http.StatusBadRequest},
		{"scope whitelist", `{"delegated_to":"` + target + `","scope":["superadmin"],"end_date":"` + future + `"}`, http.StatusBadRequest},
		{"empty scope", `{"delegated_to":"` + target + `","scope":[],"end_date":"` + future + `"}`, http.StatusBadRequest},
		{"end_date required", `{"delegated_to":"` + target + `","scope":["support"]}`, http.StatusBadRequest},
		{"end_date parse error", `{"delegated_to":"` + target + `","scope":["support"],"end_date":"garbage"}`, http.StatusBadRequest},
		{"past end_date", `{"delegated_to":"` + target + `","scope":["support"],"end_date":"` + past + `"}`, http.StatusBadRequest},
		{"end_date beyond max lifetime", `{"delegated_to":"` + target + `","scope":["support"],"end_date":"` + far + `"}`, http.StatusBadRequest},
		{"end before start", `{"delegated_to":"` + target + `","scope":["support"],"start_date":"` + future + `","end_date":"` + future + `"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+uid.String()+"/delegations", strings.NewReader(tc.body))
			req.Header.Set("X-Tenant-ID", uuid.New().String())
			if tc.name != "no admin scope" {
				req.Header.Set("X-Scopes", "tenant:admin")
			}
			rr := httptest.NewRecorder()
			h.handleDelegations(context.Background(), uid, rr, req)
			if rr.Code != tc.want {
				t.Errorf("%s: got %d, want %d (%s)", tc.name, rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}
