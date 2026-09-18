package service

// (#884 R75) pins: PAR (RFC 9126) single-use must be atomic - concurrent
// consumes of the same request_uri yield exactly ONE winner; Redis is the
// system of record when present (no local shadow copy); replays fail on
// both the Redis and the fallback legs.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeRedisRdb is a minimal RedisCmdable for the PAR regression tests.
type fakeRedisRdb struct {
	mu   sync.Mutex
	kv   map[string]string
	fail bool
}

func newFakeRedisRdb() *fakeRedisRdb { return &fakeRedisRdb{kv: map[string]string{}} }

func (f *fakeRedisRdb) Set(_ context.Context, key string, value any, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("redis down")
	}
	// Real redis stores []byte verbatim - only re-marshal non-binary values.
	switch v := value.(type) {
	case string:
		f.kv[key] = v
	case []byte:
		f.kv[key] = string(v)
	default:
		b, err := json.Marshal(value)
		if err != nil {
			return err
		}
		f.kv[key] = string(b)
	}
	return nil
}

func (f *fakeRedisRdb) SetNX(_ context.Context, key string, value any, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return false, errors.New("redis down")
	}
	if _, exists := f.kv[key]; exists {
		return false, nil
	}
	switch v := value.(type) {
	case string:
		f.kv[key] = v
	case []byte:
		f.kv[key] = string(v)
	default:
		b, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		f.kv[key] = string(b)
	}
	return true, nil
}

func (f *fakeRedisRdb) Get(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kv[key]
	if !ok {
		return "", errors.New("redis: nil")
	}
	return v, nil
}

func (f *fakeRedisRdb) GetDel(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.kv[key]
	if !ok {
		return "", errors.New("redis: nil")
	}
	delete(f.kv, key) // atomic get-and-delete
	return v, nil
}

func (f *fakeRedisRdb) Del(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.kv, key)
	return nil
}

func (f *fakeRedisRdb) ZAdd(_ context.Context, _ string, _ float64, _ string) error { return nil }

func TestPARSingleUse_Concurrent_R884(t *testing.T) {
	svc := &OAuthService{} // rdb nil -> local fallback leg
	uri := "urn:ietf:params:oauth:request_uri:r884-concurrent"
	parStore.Store(uri, parEntry{
		Request:   &PushedAuthorizationRequest{ClientID: "c1"},
		ExpiresAt: time.Now().Add(time.Minute),
	})
	parCount.Add(1)

	var wins atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.GetPushedAuthorizationRequest(uri); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("single-use violated: %d concurrent consumes succeeded, want exactly 1", wins.Load())
	}
}

func TestPARRedisSystemOfRecord_NoShadow_R884(t *testing.T) {
	svc := &OAuthService{rdb: newFakeRedisRdb()}
	uri := "urn:ietf:params:oauth:request_uri:r884-sor"
	entry := parEntry{
		Request:   &PushedAuthorizationRequest{ClientID: "c1"},
		ExpiresAt: time.Now().Add(time.Minute),
	}
	if err := svc.parStoreRedis(context.Background(), uri, entry); err != nil {
		t.Fatalf("parStoreRedis: %v", err)
	}
	if _, shadowed := parStore.Load(uri); shadowed {
		t.Error("Redis write succeeded - local shadow copy must NOT be written (#201 R79 canon)")
	}
	// First consume wins via GetDel; replay fails.
	if _, err := svc.GetPushedAuthorizationRequest(uri); err != nil {
		t.Fatalf("first consume: %v", err)
	}
	if _, err := svc.GetPushedAuthorizationRequest(uri); err == nil {
		t.Error("replay after GetDel consume must fail")
	}
}

func TestPARRedisDown_FallbackLocalStillSingleUse_R884(t *testing.T) {
	fake := newFakeRedisRdb()
	fake.fail = true // Set fails -> local fallback leg
	svc := &OAuthService{rdb: fake}
	uri := "urn:ietf:params:oauth:request_uri:r884-fallback"
	entry := parEntry{
		Request:   &PushedAuthorizationRequest{ClientID: "c1"},
		ExpiresAt: time.Now().Add(time.Minute),
	}
	if err := svc.parStoreRedis(context.Background(), uri, entry); err != nil {
		t.Fatalf("parStoreRedis fallback: %v", err)
	}
	if _, err := svc.GetPushedAuthorizationRequest(uri); err != nil {
		t.Fatalf("fallback consume: %v", err)
	}
	if _, err := svc.GetPushedAuthorizationRequest(uri); err == nil {
		t.Error("replay on the local fallback leg must fail")
	}
}

// TestPAREaperSweepAbandoned_R884 pins the reaper leg (#884): abandoned
// (expired, never consumed) pushes are swept from parStore with the
// counter returning to parity, while live entries survive.
func TestPAREaperSweepAbandoned_R884(t *testing.T) {
	now := time.Now()
	expiredKey := parRequestURIPrefix + "r884-sweep-expired"
	liveKey := parRequestURIPrefix + "r884-sweep-live"

	parStore.Store(expiredKey, parEntry{
		Request:   &PushedAuthorizationRequest{ClientID: "c1"},
		ExpiresAt: now.Add(-time.Second), // abandoned push
	})
	parStore.Store(liveKey, parEntry{
		Request:   &PushedAuthorizationRequest{ClientID: "c2"},
		ExpiresAt: now.Add(time.Minute),
	})
	before := parCount.Add(2)

	sweepExpiredPAREntries(now)

	if _, ok := parStore.Load(expiredKey); ok {
		t.Error("expired PAR entry must be swept")
	}
	if _, ok := parStore.Load(liveKey); !ok {
		t.Error("live PAR entry must survive the sweep")
	}
	if got := parCount.Load(); got != before-1 {
		t.Fatalf("parCount must drop by exactly 1 (expired only): before=%d after=%d", before, got)
	}

	// Cleanup the live entry + counter so the test leaves no residue.
	parStore.Delete(liveKey)
	parCount.Add(-1)
}
