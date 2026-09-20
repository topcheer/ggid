package router

// (#960 R59) Regression pin: resolveDevicePosture had no negative cache -
// an identity outage turned every protected-app request into a fresh +10s
// serial dial (N requests = N x 10s amplification) - and the cache grew
// without bound because stale entries were never swept.

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type r960Transport func(*http.Request) (*http.Response, error)

func (f r960Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func r960WithClient(t *testing.T, rt r960Transport) {
	t.Helper()
	old := postureHTTPClient
	postureHTTPClient = &http.Client{Transport: rt}
	t.Cleanup(func() { postureHTTPClient = old })
}

func r960JSON(code int, body string) *http.Response {
	return &http.Response{
		StatusCode: code,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestResolveDevicePosture_FailureNegativeCache(t *testing.T) {
	dials := 0
	r960WithClient(t, func(*http.Request) (*http.Response, error) {
		dials++
		return nil, errors.New("identity down")
	})
	r := &ProtectedAppRouter{}

	// Two calls inside the negative TTL: exactly one dial - the second is
	// served by the negative entry instead of hammering a dead service.
	if p := r.resolveDevicePosture("t1", "d1"); p != nil {
		t.Fatalf("failure must yield nil posture, got %+v", p)
	}
	if p := r.resolveDevicePosture("t1", "d1"); p != nil {
		t.Fatalf("second failure must yield nil posture, got %+v", p)
	}
	if dials != 1 {
		t.Fatalf("negative cache broken: %d dials for 2 calls, want 1", dials)
	}

	// After the negative TTL lapses, the next call retries (bounded
	// backoff, not a permanent denial).
	cached, ok := r.postureCache.Load("t1:d1")
	if !ok {
		t.Fatal("negative entry not stored")
	}
	entry := cached.(postureCacheEntry)
	r.postureCache.Store("t1:d1", postureCacheEntry{posture: nil, fetchedAt: entry.fetchedAt.Add(-2 * postureCacheNegativeTTL)})
	r.resolveDevicePosture("t1", "d1")
	if dials != 2 {
		t.Fatalf("expired negative entry must be retried: dials=%d, want 2", dials)
	}
}

func TestResolveDevicePosture_SuccessCacheUnchanged(t *testing.T) {
	dials := 0
	r960WithClient(t, func(*http.Request) (*http.Response, error) {
		dials++
		return r960JSON(http.StatusOK, `{"compliant":true,"posture_score":87}`), nil
	})
	r := &ProtectedAppRouter{}

	p1 := r.resolveDevicePosture("t2", "d2")
	if p1 == nil || !p1.Compliant || p1.PostureScore != 87 {
		t.Fatalf("unexpected first posture: %+v", p1)
	}
	if p2 := r.resolveDevicePosture("t2", "d2"); p2 != p1 {
		t.Fatalf("success path must serve the cached pointer, got %+v", p2)
	}
	if dials != 1 {
		t.Fatalf("success cache broken: %d dials, want 1", dials)
	}
}

func TestResolveDevicePosture_BadDecodeIsNegativeCached(t *testing.T) {
	dials := 0
	r960WithClient(t, func(*http.Request) (*http.Response, error) {
		dials++
		return r960JSON(http.StatusOK, `not-json`), nil
	})
	r := &ProtectedAppRouter{}

	if p := r.resolveDevicePosture("t3", "d3"); p != nil {
		t.Fatalf("decode failure must yield nil, got %+v", p)
	}
	if p := r.resolveDevicePosture("t3", "d3"); p != nil {
		t.Fatalf("decode failure must be negative-cached, got %+v", p)
	}
	if dials != 1 {
		t.Fatalf("decode-failure storm not bounded: dials=%d, want 1", dials)
	}
}

func TestResolveDevicePosture_Non200IsNegativeCached(t *testing.T) {
	// (#960 residual, sa-109) identity "alive but DB down" answers 500
	// with a decodable JSON error body - must not enter the 5min positive
	// cache as a zero-value (fail-deny) posture.
	dials := 0
	r960WithClient(t, func(*http.Request) (*http.Response, error) {
		dials++
		return r960JSON(http.StatusInternalServerError, `{"error":"posture lookup failed"}`), nil
	})
	r := &ProtectedAppRouter{}

	if p := r.resolveDevicePosture("t4", "d4"); p != nil {
		t.Fatalf("non-200 must yield nil, got %+v", p)
	}
	if p := r.resolveDevicePosture("t4", "d4"); p != nil {
		t.Fatalf("non-200 must be negative-cached, got %+v", p)
	}
	if dials != 1 {
		t.Fatalf("non-200 storm not bounded: dials=%d, want 1", dials)
	}
	if cached, ok := r.postureCache.Load("t4:d4"); ok {
		if entry := cached.(postureCacheEntry); entry.posture != nil {
			t.Fatal("non-200 must not be positive-cached")
		}
	}
}

func TestSweepPostureCache_DeletesStaleEntries(t *testing.T) {
	r := &ProtectedAppRouter{}
	now := time.Now()
	r.postureCache.Store("fresh:pos", postureCacheEntry{posture: &DevicePosture{}, fetchedAt: now.Add(-time.Minute)})
	r.postureCache.Store("stale:pos", postureCacheEntry{posture: &DevicePosture{}, fetchedAt: now.Add(-3 * postureCacheTTL)})
	r.postureCache.Store("fresh:neg", postureCacheEntry{posture: nil, fetchedAt: now.Add(-2 * time.Second)})
	r.postureCache.Store("stale:neg", postureCacheEntry{posture: nil, fetchedAt: now.Add(-time.Minute)})

	r.sweepPostureCache(now)

	for _, key := range []string{"fresh:pos", "fresh:neg"} {
		if _, ok := r.postureCache.Load(key); !ok {
			t.Fatalf("sweep deleted fresh entry %s", key)
		}
	}
	for _, key := range []string{"stale:pos", "stale:neg"} {
		if _, ok := r.postureCache.Load(key); ok {
			t.Fatalf("sweep kept stale entry %s", key)
		}
	}
}
