package httpserver

// (#sa-199 R268) Fail-closed tenant gate for access-review endpoints:
// a missing or malformed X-Tenant-ID header must 403 BEFORE any repo/pool
// access, mirroring the compliance_dashboard R38 precedent. Previously the
// header was parsed with a swallowed error and every read/write silently
// targeted the NIL tenant scope.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAccessReviews_TenantFailClosed(t *testing.T) {
	s := &HTTPServer{}

	cases := []struct {
		name   string
		method string
		target string
		body   string
		header string
	}{
		{"create without header", http.MethodPost, "/api/v1/audit/access-reviews", `{"user_id":"` + uuid.New().String() + `"}`, ""},
		{"create bogus header", http.MethodPost, "/api/v1/audit/access-reviews", `{"user_id":"` + uuid.New().String() + `"}`, "not-a-uuid"},
		{"list without header", http.MethodGet, "/api/v1/audit/access-reviews", "", ""},
		{"decision without header", http.MethodPost, "/api/v1/audit/access-reviews/" + uuid.New().String() + "/decision", `{"review_id":"` + uuid.New().String() + `","decision":"approve"}`, ""},
		{"decision bogus header", http.MethodPost, "/api/v1/audit/access-reviews/" + uuid.New().String() + "/decision", `{"decision":"approve"}`, "not-a-uuid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			if tc.header != "" {
				req.Header.Set("X-Tenant-ID", tc.header)
			}
			w := httptest.NewRecorder()
			if strings.Contains(tc.target, "/decision") {
				s.handleAccessReviewDecision(w, req)
			} else {
				s.handleAccessReviews(w, req)
			}
			if w.Code != http.StatusForbidden {
				t.Fatalf("expected 403 tenant fail-closed, got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}
