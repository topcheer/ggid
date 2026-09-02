package service

// (#231 R92) regression: back-channel logout markers must live in the
// SHARED store so another "replica" (a second service instance sharing the
// same Redis) sees the logout, and so the marker survives a local map wipe.

import (
	"context"
	"sync"
	"testing"
	"time"
)

// sharedFakeRdb is a map-backed RedisCmdable shared across instances.
type sharedFakeRdb struct {
	mu   sync.Mutex
	kv   map[string]string
	exp  map[string]time.Time
	fail bool
}

func newSharedFakeRdb() *sharedFakeRdb {
	return &sharedFakeRdb{kv: map[string]string{}, exp: map[string]time.Time{}}
}

func (f *sharedFakeRdb) Set(_ context.Context, k string, v any, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kv[k] = v.(string)
	f.exp[k] = time.Now().Add(ttl)
	return nil
}
func (f *sharedFakeRdb) SetNX(_ context.Context, k string, v any, ttl time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.kv[k]; ok {
		return false, nil
	}
	f.kv[k] = v.(string)
	f.exp[k] = time.Now().Add(ttl)
	return true, nil
}
func (f *sharedFakeRdb) Del(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.kv, key)
	delete(f.exp, key)
	return nil
}
func (f *sharedFakeRdb) GetDel(_ context.Context, k string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kv[k]
	if !ok || time.Now().After(f.exp[k]) {
		return "", errNotFoundKey
	}
	delete(f.kv, k)
	delete(f.exp, k)
	return v, nil
}
func (f *sharedFakeRdb) ZAdd(_ context.Context, _ string, _ float64, _ string) error {
	return nil
}
func (f *sharedFakeRdb) Get(_ context.Context, k string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kv[k]
	if !ok || time.Now().After(f.exp[k]) {
		return "", errNotFoundKey
	}
	return v, nil
}

var errNotFoundKey = &notFoundKeyErr{}

type notFoundKeyErr struct{}

func (e *notFoundKeyErr) Error() string { return "redis: nil" }

func TestBackchannelLogout_SharedAcrossReplicas(t *testing.T) {
	rdb := newSharedFakeRdb()
	replicaA, _, _, _ := newTestOAuthService()
	replicaB, _, _, _ := newTestOAuthService()
	replicaA.SetRedisClient(rdb)
	replicaB.SetRedisClient(rdb)

	if replicaB.IsSubjectLoggedOut("sub-shared-1", "") {
		t.Fatal("precondition: subject not yet logged out")
	}
	replicaA.BackchannelLogout("sub-shared-1", "")

	// The other replica must see the marker WITHOUT any local write.
	if !replicaB.IsSubjectLoggedOut("sub-shared-1", "") {
		t.Fatal("#231 logout marker must be visible to the replica that did not receive the logout_token")
	}

	// Restart simulation: local map wiped - the shared marker still holds.
	backchannelLogoutList.Delete("ggid:backchannel_logout:sub-shared-1")
	if !replicaB.IsSubjectLoggedOut("sub-shared-1", "") {
		t.Fatal("#231 marker must survive a replica restart (shared store)")
	}
}

func TestBackchannelLogout_LocalFallbackWithoutRedis(t *testing.T) {
	svc, _, _, _ := newTestOAuthService() // no Redis configured
	svc.BackchannelLogout("sub-local-1", "sid-local-1")
	if !svc.IsSubjectLoggedOut("sub-local-1", "") {
		t.Fatal("local fallback marker missing")
	}
	if !svc.IsSubjectLoggedOut("", "sid-local-1") {
		t.Fatal("local fallback sid marker missing")
	}
}
