package service

import (
	"testing"
	"time"
)

// (R63 sa-125) ScheduleRotation must return a snapshot copy, not the stored
// pointer: ExecuteRotation mutates the stored schedule in place under rs.mu
// while HTTP handlers encode the returned value without holding the lock.
// A leaked pointer made the POST /rotations/{id} response race with
// POST /rotations/{id}/execute (torn time.Time read; -race would flag it).
func TestRotationScheduler_ReturnsSnapshotNotStoredPointer(t *testing.T) {
	rs := NewRotationScheduler()
	policy := RotationPolicy{IntervalDays: 30, NotifyBeforeDays: 3}

	snap1 := rs.ScheduleRotation("cred-1", policy)

	// Mutating the caller-visible value must not corrupt scheduler state.
	// If the stored pointer had escaped, zeroing NextDue here would make the
	// stored schedule permanently "overdue" and surface in CheckDueRotations.
	snap1.NextDue = time.Time{}
	if due := rs.CheckDueRotations(); len(due) != 0 {
		t.Fatalf("external mutation of returned schedule leaked into scheduler state: got due=%v, want none", due)
	}

	// ExecuteRotation advancing the stored schedule must not rewrite the
	// previously returned snapshot (the exact response-encode race window).
	snap2 := rs.ScheduleRotation("cred-2", policy)
	snap2Due := snap2.NextDue
	res := rs.ExecuteRotation("cred-2")
	if !res.Success {
		t.Fatal("ExecuteRotation should succeed for a scheduled credential")
	}
	if !snap2.NextDue.Equal(snap2Due) {
		t.Fatalf("ExecuteRotation mutated a previously returned snapshot: NextDue changed from %v to %v (stored pointer escaped)", snap2Due, snap2.NextDue)
	}
}
