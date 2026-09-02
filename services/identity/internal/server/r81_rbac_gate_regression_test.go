package server

// (#207/#208/#209 R81) regressions: ungated identity-service admin surfaces.
// The gateway admin gate is the outer layer; these pin the in-service inner
// gate so a directly-routed mux (or a future route addition) cannot reopen
// the surface.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#207) ReBAC tuple writes are a privilege primitive: POST/DELETE must
// require tenant:admin|platform:admin; GET list stays open.
func TestReBACTuples_WriteRequiresAdminScope(t *testing.T) {
	h := &HTTPHandler{}

	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		for _, scopes := range []string{"", "users:read,audit:read", "tenant:viewer"} {
			req := httptest.NewRequest(method, "/api/v1/identity/tuples", nil)
			req.Header.Set("X-Scopes", scopes)
			w := httptest.NewRecorder()
			h.handleReBACTuples(w, req)
			if w.Code != http.StatusForbidden {
				t.Errorf("#207 %s with scopes %q: got %d, want 403", method, scopes, w.Code)
			}
		}
	}

	// Admin scope passes the gate (may then fail on nil repo/body - the
	// point is the gate no longer rejects).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/tuples", strings.NewReader("{}"))
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleReBACTuples(w, req)
	if w.Code == http.StatusForbidden {
		t.Error("#207: tenant:admin POST must pass the gate")
	}
}

// (#208) access-request approve/deny requires admin scope AND derives the
// approver from the gateway-verified X-User-ID - never the request body.
func TestAccessRequests_ResolveRequiresAdminAndVerifiedApprover(t *testing.T) {
	h := &HTTPHandler{}
	id := uuid.New().String()

	// No admin scope -> 403 before anything else.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/access-requests/"+id+"/approve", strings.NewReader(`{"approver_id":"`+id+`"}`))
	req.Header.Set("X-Scopes", "users:read")
	req.Header.Set("X-User-ID", id)
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w := httptest.NewRecorder()
	h.approveAccessRequest(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("#208 approve without admin scope: got %d, want 403", w.Code)
	}

	// Admin scope but no verified X-User-ID -> 403 (body approver_id alone
	// must never be trusted again).
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/access-requests/"+id+"/approve", strings.NewReader(`{"approver_id":"`+id+`"}`))
	req2.Header.Set("X-Scopes", "tenant:admin")
	req2 = req2.WithContext(ggidtenant.WithContext(req2.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w2 := httptest.NewRecorder()
	h.approveAccessRequest(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("#208 approve with body-only approver: got %d, want 403", w2.Code)
	}

	// Deny path: same gate.
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/access-requests/"+id+"/deny", nil)
	req3.Header.Set("X-Scopes", "users:read")
	req3.Header.Set("X-User-ID", id)
	req3 = req3.WithContext(ggidtenant.WithContext(req3.Context(), &ggidtenant.Context{TenantID: uuid.New()}))
	w3 := httptest.NewRecorder()
	h.denyAccessRequest(w3, req3)
	if w3.Code != http.StatusForbidden {
		t.Errorf("#208 deny without admin scope: got %d, want 403", w3.Code)
	}
}

// (#209) quota writes: tenant:admin only for their own tenant,
// platform:admin for any, everyone else 403. Latent path (unrouted) but
// gated before routing ever lands.
func TestTenantQuota_WriteGate(t *testing.T) {
	own := uuid.New()
	target := uuid.New()

	cases := []struct {
		name   string
		scopes string
		tenant uuid.UUID
		target uuid.UUID
		want   int
	}{
		{"no scopes", "", own, own, http.StatusForbidden},
		{"ordinary user", "users:read", own, own, http.StatusForbidden},
		{"tenant:admin other tenant", "tenant:admin", own, target, http.StatusForbidden},
		{"tenant:admin own tenant", "tenant:admin", own, own, http.StatusOK},
		{"platform:admin cross tenant", "platform:admin", own, target, http.StatusOK},
	}
	for _, tc := range cases {
		// The handler needs a valid JSON body to reach 200 on the allow
		// paths (nil repo returns error -> 500); forbid-paths must 403
		// BEFORE any repo access.
		req := httptest.NewRequest(http.MethodPut, "/api/v1/quotas/"+tc.target.String(),
			strings.NewReader(`{"max_users":100}`))
		req.Header.Set("X-Scopes", tc.scopes)
		req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tc.tenant}))
		w := httptest.NewRecorder()
		h := &HTTPHandler{}
		h.handleTenantQuota(w, req)
		if tc.want == http.StatusForbidden && w.Code != http.StatusForbidden {
			t.Errorf("#209 %s: got %d, want 403", tc.name, w.Code)
		}
		if tc.want == http.StatusOK && w.Code == http.StatusForbidden {
			t.Errorf("#209 %s: got 403, want the gate to pass", tc.name)
		}
	}
}
