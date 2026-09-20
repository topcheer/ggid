package httpserver

// (#954 R57) /api/v1/risk/evaluate had three validation gaps:
//   - missing/garbage X-Tenant-ID became uuid.Nil and LogScore INSERTed
//     Nil-tenant rows into risk_scores (orphan data no tenant-scoped read
//     can ever see back);
//   - user_id was checked for non-empty only -- an arbitrary ~1MB string
//     reached the risk_scores INSERT (TEXT column, no bound);
//   - session_id had zero validation.
// Pinned: fail-closed 400s + a valid happy path.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRiskEvaluateValidation_r954(t *testing.T) {
	s := &HTTPServer{}
	s.riskRepo = NewRiskRepo(nil) // nil pool: GetPolicy falls back to defaults, LogScore skips

	const validT = "11111111-1111-1111-1111-111111111111"
	const validU = "22222222-2222-2222-2222-222222222222"

	mk := func(tenant, body string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/risk/evaluate", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if tenant != "" {
			req.Header.Set("X-Tenant-ID", tenant)
		}
		return req
	}

	cases := []struct {
		name   string
		tenant string
		body   string
		want   int
	}{
		{"no tenant header -> 400 (was Nil-tenant row)", "", `{"user_id":"` + validU + `"}`, http.StatusBadRequest},
		{"garbage tenant header -> 400", "garbage", `{"user_id":"` + validU + `"}`, http.StatusBadRequest},
		{"garbage user_id -> 400 (was free-text INSERT)", validT, `{"user_id":"me"}`, http.StatusBadRequest},
		{"oversized user_id -> 400", validT, `{"user_id":"` + strings.Repeat("a", 512) + `"}`, http.StatusBadRequest},
		{"garbage session_id -> 400 (was zero validation)", validT, `{"user_id":"` + validU + `","session_id":"whatever"}`, http.StatusBadRequest},
		{"valid evaluate -> 200", validT, `{"user_id":"` + validU + `","session_id":"33333333-3333-3333-3333-333333333333"}`, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.handleRiskEvaluate(w, mk(c.tenant, c.body))
			if w.Code != c.want {
				t.Fatalf("got %d, want %d (body: %s)", w.Code, c.want, w.Body.String())
			}
		})
	}
}
