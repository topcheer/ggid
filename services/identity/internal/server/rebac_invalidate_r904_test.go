package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// (#904 R38) Invalidation must clear BOTH key families scoped to a
// (tenant, namespace, object): per-check results (#*) - positive "1" and
// negative "0" alike - and the direct-subjects set (ds:). The old single
// pattern missed the ds: family entirely.
func TestInvalidatePatterns_CoversBothKeyFamilies_R904(t *testing.T) {
	pats := invalidatePatterns("t1", "doc", "r1")
	if len(pats) != 2 {
		t.Fatalf("expected 2 patterns, got %v (#904 R38)", pats)
	}
	checkKey := rebacCacheKey("t1", "doc", "r1", "viewer", "user:a")
	match := func(p string) bool {
		// prefix-match semantics of SCAN glob on the concrete key
		if strings.HasSuffix(p, "#*") {
			return strings.HasPrefix(checkKey, strings.TrimSuffix(p, "*"))
		}
		return false
	}
	if !match(pats[0]) {
		t.Fatalf("check key %s not covered by %v (#904 R38)", checkKey, pats)
	}
	if pats[1] != "ggid:rebac:ds:t1:doc:r1:*" {
		t.Fatalf("ds: pattern wrong: %s (#904 R38)", pats[1])
	}
}

// End-to-end invalidation against miniredis: seed both key families, run
// InvalidateOnWrite, both must be gone.
func TestInvalidateOnWrite_ClearsBothFamilies_R904(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	cache := newRebacCache(newRelationTupleRepo(nil), rdb)
	ctx := context.Background()
	tenant := uuid.New().String()

	checkKey := rebacCacheKey(tenant, "doc", "r1", "viewer", "user:a")
	negKey := rebacCacheKey(tenant, "doc", "r1", "viewer", "user:b")
	dsKey := "ggid:rebac:ds:" + tenant + ":doc:r1:viewer"
	if err := rdb.Set(ctx, checkKey, "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, negKey, "0", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rdb.SAdd(ctx, dsKey, "user:a").Err(); err != nil {
		t.Fatal(err)
	}

	cache.InvalidateOnWrite(ctx, tenant, "doc", "r1")

	for _, k := range []string{checkKey, negKey, dsKey} {
		if rdb.Exists(ctx, k).Val() != 0 {
			t.Fatalf("key %s survived invalidation (#904 R38)", k)
		}
	}
}

// Wiring proof: the write arm must invoke invalidation after a successful
// repo write. nil pool = repo silently succeeds; the seeded cache keys must
// be dropped on the way to the 201.
func TestRebacWriteTuple_InvalidatesCache_R904(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	h := &HTTPHandler{
		rebacRepo:  newRelationTupleRepo(nil),
		rebacCache: newRebacCache(newRelationTupleRepo(nil), rdb),
	}
	ctx := context.Background()
	tenant := uuid.New()
	stale := rebacCacheKey(tenant.String(), "doc", "r1", "viewer", "user:a")
	if err := rdb.Set(ctx, stale, "1", 0).Err(); err != nil {
		t.Fatal(err)
	}

	req := tenantCtxReq(http.MethodPost, "/api/v1/identity/rebac/tuples",
		`{"namespace":"doc","object":"r1","relation":"viewer","subject":"user:a"}`)
	req = req.WithContext(ggidtenant.WithContext(req.Context(),
		&ggidtenant.Context{TenantID: tenant}))
	w := httptest.NewRecorder()
	h.rebacWriteTuple(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s (#904 R38)", w.Code, w.Body.String())
	}
	if rdb.Exists(ctx, stale).Val() != 0 {
		t.Fatal("write arm did not invalidate the stale allowed=1 cache entry (#904 R38)")
	}
}

// Same contract on the revoke arm: a delete must not keep serving stale
// allowed=true. Also proves the nil-cache gate is panic-free.
func TestRebacDeleteTuple_InvalidatesCache_R904(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	h := &HTTPHandler{
		rebacRepo:  newRelationTupleRepo(nil),
		rebacCache: newRebacCache(newRelationTupleRepo(nil), rdb),
	}
	ctx := context.Background()
	tenant := uuid.New()
	stale := rebacCacheKey(tenant.String(), "doc", "r1", "viewer", "user:a")
	if err := rdb.Set(ctx, stale, "1", 0).Err(); err != nil {
		t.Fatal(err)
	}

	req := tenantCtxReq(http.MethodPost, "/api/v1/identity/rebac/tuples",
		`{"namespace":"doc","object":"r1","relation":"viewer","subject":"user:a"}`)
	req = req.WithContext(ggidtenant.WithContext(req.Context(),
		&ggidtenant.Context{TenantID: tenant}))
	w := httptest.NewRecorder()
	h.rebacDeleteTuple(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s (#904 R38)", w.Code, w.Body.String())
	}
	if rdb.Exists(ctx, stale).Val() != 0 {
		t.Fatal("delete arm did not invalidate the stale allowed=1 cache entry (#904 R38)")
	}

	// nil-cache gate: a handler without Redis must not panic (fresh request -
	// the body above was already consumed by the first call).
	h2 := &HTTPHandler{rebacRepo: newRelationTupleRepo(nil)}
	req2 := tenantCtxReq(http.MethodPost, "/api/v1/identity/rebac/tuples",
		`{"namespace":"doc","object":"r1","relation":"viewer","subject":"user:a"}`)
	req2 = req2.WithContext(ggidtenant.WithContext(req2.Context(),
		&ggidtenant.Context{TenantID: tenant}))
	w2 := httptest.NewRecorder()
	h2.rebacDeleteTuple(w2, req2)
	if w2.Code != http.StatusNoContent {
		t.Fatalf("nil-cache delete arm expected 204, got %d (#904 R38)", w2.Code)
	}
}
