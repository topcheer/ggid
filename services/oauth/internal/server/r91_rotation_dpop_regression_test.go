package server

// (#228 R91) regressions: rotate-secret must be a REAL rotation - old
// secret verified, new hash persisted through UpdateClientSecret, no
// fabricated grace period. (#229 R91): concurrent TryBindTokenToDPoP with
// two different keys must produce exactly one winner.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

type r91RotRepo struct {
	mu       sync.Mutex
	tenant   uuid.UUID
	clientID string
	hash     string // current secret hash
	enabled  bool
}

func (r *r91RotRepo) CreateClient(context.Context, *domain.OAuthClient) error { return nil }
func (r *r91RotRepo) GetClientByID(_ context.Context, tid uuid.UUID, cid string) (*domain.OAuthClient, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tid == r.tenant && cid == r.clientID {
		return &domain.OAuthClient{ClientID: cid, TenantID: tid, Enabled: r.enabled,
			Type: domain.ClientTypeConfidential, ClientSecretHash: r.hash}, nil
	}
	return nil, &notFoundErr{}
}
func (r *r91RotRepo) ListClients(context.Context, uuid.UUID, int, int) ([]*domain.OAuthClient, int, error) {
	return nil, 0, nil
}
func (r *r91RotRepo) UpdateClient(context.Context, uuid.UUID, string, *domain.OAuthClient) (*domain.OAuthClient, error) {
	return nil, &notFoundErr{}
}
func (r *r91RotRepo) DeleteClient(context.Context, uuid.UUID, string) error { return nil }

// UpdateClientSecret is the ONLY secret-persisting path (#228): record the
// hash column write like the PG repo would.
func (r *r91RotRepo) UpdateClientSecret(_ context.Context, tid uuid.UUID, cid, expectedOldHash, newHash string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if tid != r.tenant || cid != r.clientID {
		return &notFoundErr{}
	}
	r.hash = newHash
	return nil
}

func TestRotateSecret_RealRotationPersistsHash(t *testing.T) {
	tenantA := uuid.New()
	repo := &r91RotRepo{tenant: tenantA, clientID: "gcid_r91rot", enabled: true}
	oldHash, _ := crypto.HashPassword("gcs_old_secret")
	repo.hash = oldHash
	svc := service.NewOAuthService(repo, nil, nil, nil, "test-issuer")
	h := buildHandler(svc, nil, nil, nil, nil, nil)

	// Wrong old secret: 401, hash unchanged.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients/gcid_r91rot/rotate-secret",
		strings.NewReader(`{"old_secret":"gcs_wrong"}`))
	req.Header.Set("X-Tenant-ID", tenantA.String())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("#228 wrong old secret must be 401, got %d body=%s", w.Code, w.Body.String())
	}
	repo.mu.Lock()
	if repo.hash != oldHash {
		t.Fatal("#228 failed rotation must not change the stored hash")
	}
	repo.mu.Unlock()

	// Correct old secret: 200, new_secret usable, hash column updated.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/oauth/clients/gcid_r91rot/rotate-secret",
		strings.NewReader(`{"old_secret":"gcs_old_secret"}`))
	req.Header.Set("X-Tenant-ID", tenantA.String())
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("#228 valid rotation must be 200, got %d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "grace_period") {
		t.Fatal("#228 fabricated grace period must be gone")
	}
	repo.mu.Lock()
	newHash := repo.hash
	repo.mu.Unlock()
	if newHash == oldHash {
		t.Fatal("#228 rotation must persist the new hash via UpdateClientSecret")
	}
	if ok, _ := crypto.VerifyPassword("gcs_old_secret", newHash); ok {
		t.Fatal("#228 old secret must no longer verify after rotation")
	}
}

// (#229) exactly one of two concurrent binds with different keys wins.
func TestTryBindDPoP_ConcurrentSingleWinner(t *testing.T) {
	dpopCache.Delete("tok-r91-race")
	defer dpopCache.Delete("tok-r91-race")
	dpopCache.Delete("tok-r91-race-b")
	defer dpopCache.Delete("tok-r91-race-b")

	const racers = 8
	results := make([]bool, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = TryBindTokenToDPoP(context.Background(), "tok-r91-race", "jkt-racer-"+string(rune('a'+i)))
		}(i)
	}
	close(start)
	wg.Wait()
	wins := 0
	for _, ok := range results {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("#229 exactly one racer must win the write-once bind, got %d", wins)
	}
}
