package repository

// (R65) pins EvaluateAgainst - the in-memory half of Evaluate that the CAE
// sweep uses against a per-tenant prefetched policy list. The sweep path
// and the single-session path share this function so their semantics
// cannot drift.

import (
	"testing"
)

func r65CAP(name, action string, enabled bool, riskGT int) *ConditionalAccessPolicy {
	return &ConditionalAccessPolicy{
		Name:       name,
		Action:     action,
		Enabled:    enabled,
		Conditions: Conditions{RiskScoreGreaterThan: &riskGT},
	}
}

func TestEvaluateAgainst_EmptyAllows(t *testing.T) {
	for _, policies := range [][]*ConditionalAccessPolicy{nil, {}} {
		action, policy := EvaluateAgainst(policies, EvalContext{RiskScore: 90})
		if action != ActionAllow || policy != nil {
			t.Fatalf("nil/empty policy list must allow, got %q/%v", action, policy)
		}
	}
}

func TestEvaluateAgainst_DisabledSkipped(t *testing.T) {
	policies := []*ConditionalAccessPolicy{r65CAP("off-deny", ActionBlock, false, 0)}
	action, policy := EvaluateAgainst(policies, EvalContext{RiskScore: 90})
	if action != ActionAllow || policy != nil {
		t.Fatalf("disabled policy must not match, got %q/%v", action, policy)
	}
}

func TestEvaluateAgainst_FirstEnabledMatchWins(t *testing.T) {
	// ListByTenant orders priority DESC; the first enabled match must win.
	policies := []*ConditionalAccessPolicy{
		r65CAP("high-deny", ActionBlock, true, 50),  // matches risk 90
		r65CAP("low-block", ActionBlock, true, 10), // would also match
	}
	action, policy := EvaluateAgainst(policies, EvalContext{RiskScore: 90})
	if action != ActionBlock || policy == nil || policy.Name != "high-deny" {
		t.Fatalf("first enabled match must win, got %q/%v", action, policy)
	}
}

func TestEvaluateAgainst_NoMatchAllows(t *testing.T) {
	policies := []*ConditionalAccessPolicy{r65CAP("deny-high", ActionBlock, true, 90)}
	action, policy := EvaluateAgainst(policies, EvalContext{RiskScore: 10})
	if action != ActionAllow || policy != nil {
		t.Fatalf("unmatched conditions must allow, got %q/%v", action, policy)
	}
}

func TestEvaluateAgainst_MatchReturnsPolicyPointer(t *testing.T) {
	p := r65CAP("deny", ActionBlock, true, 0)
	action, got := EvaluateAgainst([]*ConditionalAccessPolicy{p}, EvalContext{RiskScore: 5})
	if action != ActionBlock || got != p {
		t.Fatalf("matched policy pointer must be returned for eval logging, got %q/%v", action, got)
	}
}
