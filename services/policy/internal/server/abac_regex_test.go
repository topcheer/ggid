package httpserver

// (#59 R29) Regression: an invalid user-supplied regex in an ABAC evaluate
// condition must be annotated (invalid_regex) instead of silently evaluating
// as "no match" - callers previously could not distinguish a typo'd rule
// regex from a legitimate non-match.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func abacEval(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/abac/evaluate", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.handleABACEvaluate(w, req)
	return w
}

func TestABACEvaluate_InvalidRegexAnnotated(t *testing.T) {
	w := abacEval(t, `{"attributes":{"email":"a@b.c"},"conditions":[{"field":"email","operator":"regex","value":"("}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Matched      bool `json:"matched"`
		MatchedRules []struct {
			Field        string `json:"field"`
			Matched      bool   `json:"matched"`
			InvalidRegex bool   `json:"invalid_regex"`
		} `json:"matched_rules"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.MatchedRules) != 1 {
		t.Fatalf("expected 1 rule, got %d", len(resp.MatchedRules))
	}
	if !resp.MatchedRules[0].InvalidRegex {
		t.Fatal("invalid pattern must be annotated with invalid_regex:true")
	}
	if resp.MatchedRules[0].Matched {
		t.Fatal("invalid pattern must not report matched:true")
	}
}

func TestABACEvaluate_ValidRegexNoAnnotation(t *testing.T) {
	w := abacEval(t, `{"attributes":{"email":"a@b.c"},"conditions":[{"field":"email","operator":"regex","value":"^a@.*$"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Matched      bool `json:"matched"`
		MatchedRules []struct {
			Field        string `json:"field"`
			Matched      bool   `json:"matched"`
			InvalidRegex bool   `json:"invalid_regex"`
		} `json:"matched_rules"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.MatchedRules) != 1 || !resp.MatchedRules[0].Matched {
		t.Fatal("valid pattern should match")
	}
	if resp.MatchedRules[0].InvalidRegex {
		t.Fatal("valid pattern must not carry invalid_regex")
	}
	if !resp.Matched {
		t.Fatal("overall matched should be true")
	}
}

func TestABACEvaluate_MethodNotAllowed(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/policies/abac/evaluate", nil)
	w := httptest.NewRecorder()
	s.handleABACEvaluate(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}
