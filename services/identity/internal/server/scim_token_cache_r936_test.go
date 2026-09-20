package server

// (#936 R51) SCIM token hot-path cache + debounce legs. The cache makes the
// FindByHash SELECT skippable within a 5s positive-TTL window and collapses
// UpdateLastUsed UPDATEs to one per token per minute. All legs run without a
// live PG: the scimRepo has a nil pool, so FindByHash returns (nil, nil) and
// a cache MISS necessarily 401s - a pass-through therefore proves the cache
// was consulted, and vice versa.
//
// Legs:
//  1. cache hit (fresh entry, no expiry)  -> next handler reached (no DB hit)
//  2. cache hit but token expired         -> 401 (expiry re-evaluated per request)
//  3. cache entry past TTL                -> treated as miss (401 via nil pool)
//     and lazily evicted from the cache
//  4. last_used debounce: within window   -> lastUsedWrite unchanged (no spawn)
//     past window                         -> lastUsedWrite CAS'd forward

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

func r936Handler() *HTTPHandler {
	// nil-pool repo: any FindByHash call yields (nil, nil) -> 401.
	return &HTTPHandler{scimRepo: &scimTokenRepo{}}
}

func r936CacheKey(t *testing.T, token string) string {
	t.Helper()
	t.Setenv("GGID_INTERNAL_SECRET", "r936-test-secret")
	return hashSCIMToken(token)
}

func TestSCIMTokenAuth_CacheHit_SkipsDB_R936(t *testing.T) {
	h := r936Handler()
	token := "ggid_scim_r936_hit_" + uuid.NewString()[:8]
	key := r936CacheKey(t, token)
	defer scimTokenCache.Delete(key)

	scimTokenCache.Store(key, &scimTokenCacheEntry{
		token:    &SCIMToken{ID: uuid.New(), TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")},
		cachedAt: time.Now(),
	})

	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/scim/v2/Users", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.scimTokenAuth(next).ServeHTTP(w, req)

	if !called || w.Code != http.StatusOK {
		t.Fatalf("leg1: cache hit must reach next handler without DB, called=%v code=%d body=%s", called, w.Code, w.Body.String())
	}
}

func TestSCIMTokenAuth_CacheHit_ExpiredToken_401_R936(t *testing.T) {
	h := r936Handler()
	token := "ggid_scim_r936_exp_" + uuid.NewString()[:8]
	key := r936CacheKey(t, token)
	defer scimTokenCache.Delete(key)

	past := time.Now().Add(-time.Minute)
	scimTokenCache.Store(key, &scimTokenCacheEntry{
		token:    &SCIMToken{ID: uuid.New(), ExpiresAt: &past},
		cachedAt: time.Now(),
	})

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/scim/v2/Users", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.scimTokenAuth(next).ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("leg2: expired token on cache hit must 401, got %d", w.Code)
	}
}

func TestSCIMTokenAuth_TTLExpiry_GoesToDBAndEvicts_R936(t *testing.T) {
	h := r936Handler()
	token := "ggid_scim_r936_ttl_" + uuid.NewString()[:8]
	key := r936CacheKey(t, token)

	scimTokenCache.Store(key, &scimTokenCacheEntry{
		token:    &SCIMToken{ID: uuid.New()},
		cachedAt: time.Now().Add(-2 * scimTokenCacheTTL), // stale
	})

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/scim/v2/Users", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.scimTokenAuth(next).ServeHTTP(w, req)

	// Nil pool: a TTL-expired entry must fall through to FindByHash -> 401.
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("leg3: stale entry must be treated as a miss (401 via nil pool), got %d", w.Code)
	}
	if _, still := scimTokenCache.Load(key); still {
		t.Fatalf("leg3: stale entry must be lazily evicted from the cache")
	}
}

func TestSCIMTokenAuth_LastUsedDebounce_R936(t *testing.T) {
	h := r936Handler()

	// Window open (last write 30s ago): no spawn, timestamp unchanged.
	token := "ggid_scim_r936_deb1_" + uuid.NewString()[:8]
	key := r936CacheKey(t, token)
	defer scimTokenCache.Delete(key)
	recent := time.Now().Add(-30 * time.Second).UnixNano()
	e := &scimTokenCacheEntry{token: &SCIMToken{ID: uuid.New()}, cachedAt: time.Now()}
	e.lastUsedWrite.Store(recent)
	scimTokenCache.Store(key, e)

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/scim/v2/Users", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.scimTokenAuth(next).ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("leg4a: debounced request must still pass, got %d", w.Code)
	}
	if got := e.lastUsedWrite.Load(); got != recent {
		t.Fatalf("leg4a: within window lastUsedWrite must be unchanged, got %d want %d", got, recent)
	}

	// Window closed (last write 90s ago): CAS fires, timestamp moves forward.
	token2 := "ggid_scim_r936_deb2_" + uuid.NewString()[:8]
	key2 := r936CacheKey(t, token2)
	defer scimTokenCache.Delete(key2)
	old := time.Now().Add(-90 * time.Second).UnixNano()
	e2 := &scimTokenCacheEntry{token: &SCIMToken{ID: uuid.New()}, cachedAt: time.Now()}
	e2.lastUsedWrite.Store(old)
	scimTokenCache.Store(key2, e2)

	req = httptest.NewRequest(http.MethodGet, "/scim/v2/Users", nil)
	req.Header.Set("Authorization", "Bearer "+token2)
	w = httptest.NewRecorder()
	h.scimTokenAuth(next).ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("leg4b: request must pass, got %d", w.Code)
	}
	if got := e2.lastUsedWrite.Load(); got <= old {
		t.Fatalf("leg4b: past window lastUsedWrite must CAS forward, old=%d got=%d", old, got)
	}
}
