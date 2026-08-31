package httpserver

// (#96 R42) Regression: GDPR erasure (V1 + V2) is platform-admin-only -
// previously any tenant:admin (via the /api/v1/audit/ gateway prefix) could
// anonymize ANOTHER tenant's audit trail by supplying a foreign user_id.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGDPRForget_PlatformAdminOnly(t *testing.T) {
	s := &HTTPServer{}

	cases := []struct {
		name   string
		scopes string
		want   int
	}{
		{"no scopes", "", http.StatusForbidden},
		{"ordinary user", "audit:read", http.StatusForbidden},
		{"tenant admin NOT enough (cross-tenant erasure)", "tenant:admin", http.StatusForbidden},
		{"platform admin passes the gate (pool nil -> 503 later)", "platform:admin", http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/gdpr/forget?user_id=11111111-1111-1111-1111-111111111111", nil)
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		rr := httptest.NewRecorder()
		s.handleGDPRForget(rr, req)
		if rr.Code != tc.want {
			t.Fatalf("%s: got %d want %d (#96)", tc.name, rr.Code, tc.want)
		}
	}

	// V2 shares the gate (GET list path).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/gdpr-forget", nil)
	rr := httptest.NewRecorder()
	s.handleGDPRForgetV2(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("V2 without scopes: got %d want 403 (#96)", rr.Code)
	}
}
