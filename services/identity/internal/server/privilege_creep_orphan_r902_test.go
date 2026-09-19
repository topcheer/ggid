package server

import (
	"testing"

	"github.com/google/uuid"
)

// (#902 R37) orphan detection contract: users that still carry
// permissions but are absent from the active list must be reported.
// The old in-loop check (!activeSet[userID] while ranging over
// activeUserIDs) was a tautology and could never fire.
func TestDetectOrphans_OrphanReported_R902(t *testing.T) {
	orphan := uuid.New().String()
	active := uuid.New().String()
	perms := map[string][]string{
		orphan: {"users:read", "users:write"},
		active: {"users:read"},
	}
	activeSet := map[string]bool{active: true}

	got := detectOrphans(perms, activeSet)
	if len(got) != 1 || got[0] != orphan {
		t.Fatalf("expected orphan %s, got %v (#902 R37)", orphan, got)
	}
}

// Empty permission lists, invalid UUIDs and active users must all be
// skipped; output must be deterministically sorted.
func TestDetectOrphans_SkipsAndDeterminism_R902(t *testing.T) {
	a := uuid.New().String()
	b := uuid.New().String()
	active := uuid.New().String()
	noPerms := uuid.New().String()
	perms := map[string][]string{
		b:            {"p1"},
		"not-a-uuid": {"p2"}, // invalid UUID: skipped
		noPerms:      nil,    // zero perms: skipped
		a:            {"p3"},
		active:       {"p4"}, // active: skipped
	}

	got := detectOrphans(perms, map[string]bool{active: true})
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("expected sorted orphans [%s %s], got %v (#902 R37)", a, b, got)
	}
}
