package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#177 R70) Regression: delegation lifetime must be capped at 7 days.
// The old validation rejected only past dates - expires_in_hours=876000
// (100 years) or expires_at=9999-12-31 created a de-facto permanent scoped
// delegation that survived the grantor losing the scopes (sibling of the
// #87 R39 impersonation-consent cap).
func TestDelegation_CreateLifetimeCap(t *testing.T) {
	// Empty concrete repo: passes the not-configured early return so the
	// lifetime cap is what rejects (the cap fires before any repo call).
	h := &Handler{delRepo: &delegationRepo{}}
	cases := []struct {
		name string
		body string
	}{
		{"hundred-year-hours", `{"delegatee_id":"11111111-1111-1111-1111-111111111111","scopes":["read"],"expires_in_hours":876000}`},
		{"far-future-rfc3339", `{"delegatee_id":"11111111-1111-1111-1111-111111111111","scopes":["read"],"expires_at":"9999-12-31T00:00:00Z"}`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/delegations", strings.NewReader(tc.body))
		req.Header.Set("X-User-ID", "22222222-2222-2222-2222-222222222222")
		req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.MustParse("33333333-3333-3333-3333-333333333333")}))
		w := httptest.NewRecorder()
		h.handleDelegations(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400 (lifetime cap), got %d", tc.name, w.Code)
		}
	}
}

// (#177 R70 rider) nil-repo POST must be an honest 503, not empty-200.
func TestDelegation_CreateNotConfigured(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/delegations", nil)
	w := httptest.NewRecorder()
	h.handleDelegations(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 when delegations not configured, got %d", w.Code)
	}
}
