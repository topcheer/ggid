package service

import (
	"context"
	"testing"
)

// (#525 R305) the group evaluator must fail closed on shapes it cannot
// interpret: unknown operators and empty NOT groups previously evaluated
// true (vacuous allow), diverging from the fail-closed evalLeaf default.
func TestEvalConditionGroup_FailClosed_R305(t *testing.T) {
	attrs := map[string]any{"department": "eng"}

	unknown := &ConditionGroup{Op: ConditionOp("XOR"), Conditions: []LeafCondition{{Attribute: "department", Operator: "eq", Value: "eng"}}}
	if EvalConditionGroup(context.Background(), unknown, attrs) {
		t.Fatalf("unknown operator must fail closed (was allow) (#525 R305)")
	}

	emptyNot := &ConditionGroup{Op: OpNot}
	if EvalConditionGroup(context.Background(), emptyNot, attrs) {
		t.Fatalf("empty NOT group must fail closed (was allow) (#525 R305)")
	}

	// Sanity: the known operators keep their semantics.
	and := &ConditionGroup{Op: OpAnd, Conditions: []LeafCondition{
		{Attribute: "department", Operator: "eq", Value: "eng"},
	}}
	if !EvalConditionGroup(context.Background(), and, attrs) {
		t.Fatalf("AND with a matching leaf must allow (#525 R305)")
	}
	not := &ConditionGroup{Op: OpNot, Conditions: []LeafCondition{
		{Attribute: "department", Operator: "eq", Value: "eng"},
	}}
	if EvalConditionGroup(context.Background(), not, attrs) {
		t.Fatalf("NOT with a matching leaf must deny (#525 R305)")
	}
}
