package service

import (
	"sync"
	"testing"
)

// (#550 C2 R317) GetRecoveryAuditTrail must return a copy (same family as
// #550 C1): the internal alias raced appendAudit under -race.
func TestGetRecoveryAuditTrail_CopyNotAlias_R317(t *testing.T) {
	s := NewIdentityRecoveryService()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _ = s.GetRecoveryAuditTrail() }()
		go func() {
			defer wg.Done()
			s.mu.Lock()
			s.audit = append(s.audit, RecoveryAuditEntry{RequestID: "r", Action: "test"})
			s.mu.Unlock()
		}()
	}
	wg.Wait()
	// Mutation of the returned slice must not leak.
	got := s.GetRecoveryAuditTrail()
	if len(got) > 0 {
		got[0].RequestID = "tampered"
		if s.GetRecoveryAuditTrail()[0].RequestID == "tampered" {
			t.Fatal("must return a copy, not the internal alias (#550 C2 R317)")
		}
	}
}
