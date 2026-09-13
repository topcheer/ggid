package server

// (#587 R29) ListActiveKeys/ListHistory used to `continue` past Scan errors
// and never check rows.Err(): a mid-iteration connection reset produced a
// TRUNCATED key inventory reported as 200 (operators could deregister
// grace keys verification still trusts). Pins: dead-pool errors propagate
// (never a fabricated empty/truncated 200).

import (
	"context"
	"testing"
)

func TestListActiveKeys_DeadPoolErrors(t *testing.T) {
	repo := newKeyRotationRepo(lazyDeadPool(t))
	if _, err := repo.ListActiveKeys(context.Background()); err == nil {
		t.Fatal("ListActiveKeys must propagate read errors, not fabricate an empty list")
	}
}

func TestListHistory_DeadPoolErrors(t *testing.T) {
	repo := newKeyRotationRepo(lazyDeadPool(t))
	if _, err := repo.ListHistory(context.Background(), 10); err == nil {
		t.Fatal("ListHistory must propagate read errors, not fabricate a truncated list")
	}
}
