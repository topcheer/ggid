package httpserver

// (#476 R270) pin: the policy simulate arm caps both sides of the nested
// case x rule evaluation (unbounded request-driven compute before R270).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPolicySimulate_Bounds(t *testing.T) {
	s := &HTTPServer{}

	// 101 proposed rules -> 400 (sibling cap style: http.go UserIDs<=1000).
	rules := make([]string, 101)
	tc := `{"user_id":"u","action":"read","resource":"users/*","role":"viewer"}`
	for i := range rules {
		rules[i] = `{"effect":"allow","action":"read","resource":"users/*"}`
	}
	body := `{"proposed_rules":[` + strings.Join(rules, ",") + `],"test_cases":[` + tc + `]}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/simulate", strings.NewReader(body))
	s.handlePolicySimulate(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("101 rules: got %d want 400", w.Code)
	}

	// 101 test cases (1 rule) -> 400.
	cases := make([]string, 101)
	for i := range cases {
		cases[i] = tc
	}
	body2 := `{"proposed_rules":[{"effect":"allow","action":"read","resource":"users/*"}],"test_cases":[` + strings.Join(cases, ",") + `]}`
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/policies/simulate", strings.NewReader(body2))
	s.handlePolicySimulate(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Errorf("101 cases: got %d want 400", w2.Code)
	}
}
