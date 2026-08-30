package server

// (#55 R28) Regression: JML rule creation must honor explicit enabled=false
// (draft) instead of silently force-enabling it into an all-user always-on
// rule (matchConditions returns true for empty conditions). Mirrors the
// *bool semantics of the sibling /users/lifecycle/rules handler.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func newJMLTestHandler() *HTTPHandler {
	// nil-pool repo: CreateRule succeeds as a no-op, so the handler's
	// decode/semantics path runs end-to-end without a DB.
	return &HTTPHandler{lifecycleRepo: newLifecycleRepo(nil)}
}

func jmlRuleRequest(t *testing.T, body string) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/lifecycle/rules", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	*req = *req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	w := httptest.NewRecorder()
	return w, req
}

func TestJMLCreateRule_ExplicitDisabledStaysDisabled(t *testing.T) {
	h := newJMLTestHandler()
	w, req := jmlRuleRequest(t, `{"name":"draft","trigger":"leaver","enabled":false}`)
	h.jmlCreateRule(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var rule LifecycleRule
	if err := json.Unmarshal(w.Body.Bytes(), &rule); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rule.Enabled {
		t.Fatal("explicit enabled:false must stay disabled - forced-enable recreated an all-user always-on rule")
	}
}

func TestJMLCreateRule_OmittedEnabledDefaultsTrue(t *testing.T) {
	h := newJMLTestHandler()
	w, req := jmlRuleRequest(t, `{"name":"active-by-default","trigger":"joiner"}`)
	h.jmlCreateRule(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var rule LifecycleRule
	if err := json.Unmarshal(w.Body.Bytes(), &rule); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !rule.Enabled {
		t.Fatal("omitted enabled must default to true (sibling-handler semantics)")
	}
}

func TestJMLCreateRule_ExplicitEnabledFalseWithConditionsAlsoStaysDisabled(t *testing.T) {
	// The old heuristic only forced enable when Conditions == nil; the
	// pointer fix must also keep explicit false WITH conditions disabled.
	h := newJMLTestHandler()
	w, req := jmlRuleRequest(t, `{"name":"scoped-draft","trigger":"mover","conditions":{"department":"eng"},"enabled":false}`)
	h.jmlCreateRule(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var rule LifecycleRule
	if err := json.Unmarshal(w.Body.Bytes(), &rule); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rule.Enabled {
		t.Fatal("explicit enabled:false with conditions must stay disabled")
	}
	if rule.Conditions["department"] != "eng" {
		t.Fatalf("conditions not preserved: %v", rule.Conditions)
	}
}

func TestJMLCreateRule_MissingFields(t *testing.T) {
	h := newJMLTestHandler()
	w, req := jmlRuleRequest(t, `{"trigger":"leaver"}`)
	h.jmlCreateRule(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}
