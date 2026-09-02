package service

// (#221/#222 R88) regressions for the agent registry:
// - #221: stale local cache (older than agentCacheTTL) must re-check Redis;
//   a Redis-reported deletion must evict the local entry (cross-instance
//   revocation/deletion visibility).
// - #222: UpdateAgentStatus/UpdateAgentScopes must publish a CLONE, never
//   mutate the shared *AgentRegistration in place (data race with
//   concurrent ExchangeAgentToken/GetAgent readers).

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// agentRdbFake is a minimal RedisCmdable whose Get is scripted.
type agentRdbFake struct {
	get func(key string) (string, error)
}

func (f *agentRdbFake) Set(context.Context, string, any, time.Duration) error { return nil }
func (f *agentRdbFake) SetNX(context.Context, string, any, time.Duration) (bool, error) {
	return true, nil
}
func (f *agentRdbFake) Get(_ context.Context, key string) (string, error) {
	return f.get(key)
}
func (f *agentRdbFake) GetDel(_ context.Context, key string) (string, error) {
	return "", errors.New("unused")
}
func (f *agentRdbFake) Del(context.Context, string) error                   { return nil }
func (f *agentRdbFake) ZAdd(context.Context, string, float64, string) error { return nil }

func TestAgentUpdate_PublishesClone(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	agentMu.Lock()
	orig := &AgentRegistration{
		ID: uuid.New(), TenantID: uuid.New(), Name: "a", OwnerUserID: uuid.New(),
		Status: AgentStatusActive, AllowedScopes: []string{"users:read"},
	}
	agentStore[orig.ID] = orig
	agentCachedAt[orig.ID] = time.Now()
	agentMu.Unlock()

	if err := svc.UpdateAgentStatus(context.Background(), orig.ID, AgentStatusRevoked); err != nil {
		t.Fatalf("UpdateAgentStatus: %v", err)
	}
	// The ORIGINAL struct must be untouched (no in-place mutation).
	if orig.Status != AgentStatusActive {
		t.Fatal("#222: UpdateAgentStatus mutated the shared registration in place")
	}
	agentMu.RLock()
	stored := agentStore[orig.ID]
	agentMu.RUnlock()
	if stored == orig {
		t.Fatal("#222: registry still holds the original pointer - update must publish a clone")
	}
	if stored.Status != AgentStatusRevoked {
		t.Fatalf("#222: stored status = %s, want revoked", stored.Status)
	}

	if err := svc.UpdateAgentScopes(context.Background(), orig.ID, []string{"users:read", "roles:read"}); err != nil {
		t.Fatalf("UpdateAgentScopes: %v", err)
	}
	if len(orig.AllowedScopes) != 1 {
		t.Fatal("#222: UpdateAgentScopes mutated the shared registration's scopes in place")
	}
}

func TestAgentLoad_StaleCacheRechecksRedis(t *testing.T) {
	svc, _, _, _ := newTestOAuthService()
	id := uuid.New()
	agentMu.Lock()
	agentStore[id] = &AgentRegistration{ID: id, Status: AgentStatusActive}
	agentCachedAt[id] = time.Now().Add(-2 * agentCacheTTL) // stale
	agentMu.Unlock()

	// Redis says the agent was deleted elsewhere -> local entry evicted.
	// Both shapes must evict: legacy ("", nil) and real go-redis redis.Nil.
	for _, miss := range []func(string) (string, error){
		func(string) (string, error) { return "", nil },
		func(string) (string, error) { return "", goredis.Nil },
	} {
		svc.SetRedisClient(&agentRdbFake{get: miss})
		if _, ok := svc.agentLoadRedis(context.Background(), id); ok {
			t.Fatal("#221: stale entry + Redis-reported deletion must return not-found")
		}
		agentMu.Lock()
		agentStore[id] = &AgentRegistration{ID: id, Status: AgentStatusActive}
		agentCachedAt[id] = time.Now().Add(-2 * agentCacheTTL) // stale again
		agentMu.Unlock()
	}
	if _, ok := svc.agentLoadRedis(context.Background(), id); ok {
		t.Fatal("#221: stale entry + Redis-reported deletion must return not-found")
	}
	agentMu.RLock()
	_, still := agentStore[id]
	agentMu.RUnlock()
	if still {
		t.Fatal("#221: stale entry must be evicted locally after Redis deletion")
	}

	// Fresh entry: served from memory even when Redis would say otherwise.
	agentMu.Lock()
	agentStore[id] = &AgentRegistration{ID: id, Status: AgentStatusActive}
	agentCachedAt[id] = time.Now()
	agentMu.Unlock()
	svc.SetRedisClient(&agentRdbFake{get: func(string) (string, error) { return "", nil }})
	if a, ok := svc.agentLoadRedis(context.Background(), id); !ok || a.Status != AgentStatusActive {
		t.Fatal("#221: fresh entry must serve from memory without Redis probe")
	}

	// Redis error on a stale entry: keep serving the cached copy.
	agentMu.Lock()
	agentCachedAt[id] = time.Now().Add(-2 * agentCacheTTL)
	agentMu.Unlock()
	svc.SetRedisClient(&agentRdbFake{get: func(string) (string, error) { return "", errors.New("down") }})
	if a, ok := svc.agentLoadRedis(context.Background(), id); !ok || a.Status != AgentStatusActive {
		t.Fatal("#221: Redis error on stale entry must fall back to the cached copy")
	}
}
