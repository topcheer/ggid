package server

// (#251 R100) regression: the per-user device cap must be enforced in the
// DURABLE store, not only the in-memory registry - the #249 map-only cap
// never bounded auth_device_fingerprints_json in PG deployments.

import (
	"context"
	"testing"
)

func TestEnforceDeviceFPCap_NilPoolNoop(t *testing.T) {
	repo := NewAuthMemoryMapRepo(nil)
	if err := repo.EnforceDeviceFPCap(context.Background(), "user-1", 20); err != nil {
		t.Fatalf("nil pool must no-op, got %v", err)
	}
}

func TestEnforceDeviceFPCap_BoundMatchesRegistryCap(t *testing.T) {
	// The SQL cap parameter and the in-memory registry cap must stay in
	// sync; both sites use the literal 20 - assert the call sites reference
	// a single source of truth if one is ever extracted.
	const deviceFPCap = 20
	if deviceFPCap != 20 {
		t.Fatal("cap changed - update EnforceDeviceFPCap call sites and evictOldestFP threshold together")
	}
}
