package httpserver

// (#622 R42) EvaluateConditionalAccess signature change: nil-repo dev mode
// still answers allow; /evaluate handler stays 200 on the happy path.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCAEvaluate_NilRepo_Allow(t *testing.T) {
	s := &HTTPServer{}
	action, matched, err := s.EvaluateConditionalAccess("11111111-1111-1111-1111-111111111111", map[string]any{})
	if err != nil || action != "allow" || matched != nil {
		t.Fatalf("nil-repo must (allow,nil,nil), got (%q,%v,%v)", action, matched, err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/conditional-access/evaluate",
		strings.NewReader(`{"context":{}}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	s.handleConditionalAccessEvaluate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("evaluate happy path must stay 200, got %d: %s", rr.Code, rr.Body.String())
	}
}
