package service

import (
	"sync"
	"testing"
)

// (#550 C1 R317) ListVersions must return a copy: it used to hand out the
// internal slice alias, so a concurrent CreateVersion/RollbackVersion
// append (writing the shared backing array when cap > len) raced the
// handler's unlocked json encode loop. Run with -race.
func TestListVersions_CopyNotAlias_R317(t *testing.T) {
	s := NewPolicyVersioningService()
	s.CreateVersion("p1", "tester", "d1")

	got := s.ListVersions("p1")
	if len(got) != 1 {
		t.Fatalf("want 1 version, got %d (#550 C1 R317)", len(got))
	}
	// Mutating the returned slice must not leak into the service state.
	got[0].VersionID = "tampered"
	fresh := s.ListVersions("p1")
	if fresh[0].VersionID == "tampered" {
		t.Fatal("ListVersions must return a copy, not the internal alias (#550 C1 R317)")
	}

	// Concurrent read/write: -race must stay silent.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _ = s.ListVersions("p1") }()
		go func() { defer wg.Done(); s.CreateVersion("p1", "tester", "dx") }()
	}
	wg.Wait()
}
