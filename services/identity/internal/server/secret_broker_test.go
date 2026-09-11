package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

func TestGenerateDynamicCredential_Format(t *testing.T) {
	targetID := uuid.New()
	cred := GenerateDynamicCredential(targetID, "user-123", time.Now().Add(time.Hour))
	if len(cred) < 20 {
		t.Errorf("credential too short: %s", cred)
	}
	if cred[:4] != "ztb_" {
		t.Errorf("credential should start with ztb_: %s", cred)
	}
}

func TestGenerateDynamicCredential_Unique(t *testing.T) {
	targetID := uuid.New()
	c1 := GenerateDynamicCredential(targetID, "user-1", time.Now().Add(time.Hour))
	c2 := GenerateDynamicCredential(targetID, "user-1", time.Now().Add(time.Hour))
	if c1 == c2 {
		t.Error("credentials should be unique even for same params")
	}
}

func TestSecretBrokerRepo_NilPool(t *testing.T) {
	repo := newSecretBrokerRepo(nil)
	targets, err := repo.ListTargets(nil, uuid.Nil)
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(targets) != 0 {
		t.Error("nil pool should return empty")
	}
	grants, err := repo.ListActiveGrants(nil, uuid.Nil)
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(grants) != 0 {
		t.Error("nil pool should return empty")
	}
}

func TestSecretBrokerRepo_NilGrantsByTarget(t *testing.T) {
	repo := newSecretBrokerRepo(nil)
	grants, err := repo.ListGrantsByTarget(nil, uuid.New(), uuid.New())
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(grants) != 0 {
		t.Error("nil pool should return empty")
	}
}

func TestSecretBrokerRepo_CleanupExpired(t *testing.T) {
	repo := newSecretBrokerRepo(nil)
	deleted, err := repo.CleanupExpired(nil, uuid.New())
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if deleted != 0 {
		t.Error("nil pool should delete 0")
	}
}

func TestSecretTargetDefaults(t *testing.T) {
	repo := newSecretBrokerRepo(nil)
	t1 := SecretTarget{Name: "prod-db", Type: "db", TTLSeconds: 0}
	// With nil pool, CreateTarget is a no-op (returns nil immediately)
	if err := repo.CreateTarget(nil, &t1); err != nil {
		t.Errorf("nil pool CreateTarget should not error: %v", err)
	}
	// With nil pool, ListTargets returns empty slice
	targets, _ := repo.ListTargets(nil, uuid.Nil)
	if len(targets) != 0 {
		t.Error("nil pool should return empty list")
	}
}

// (#502 R289) pins the TTL bound on BOTH the create and update paths: the
// cap fires BEFORE any store access, so a nil repo still yields the honest
// 400 instead of reaching the store-unavailable 503.
func TestSecretTargetTTLCapBothPaths(t *testing.T) {
	h := &HTTPHandler{}
	tc := &ggidtenant.Context{TenantID: uuid.New()}

	// Create path: POST with an over-cap TTL must 400.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/secret-broker/targets",
		strings.NewReader(`{"name":"t","type":"vault","ttl_seconds":99999999}`))
	rr := httptest.NewRecorder()
	h.sbTargets(rr, req, tc)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("create: expected 400 for over-cap ttl_seconds, got %d (%s)", rr.Code, rr.Body.String())
	}

	// Update path: PUT with a negative TTL must 400 the same way.
	req2 := httptest.NewRequest(http.MethodPut, "/api/v1/secret-broker/targets/"+uuid.New().String(),
		strings.NewReader(`{"name":"t","type":"vault","ttl_seconds":-5}`))
	rr2 := httptest.NewRecorder()
	h.sbTargetByID(rr2, req2, tc)
	if rr2.Code != http.StatusBadRequest {
		t.Errorf("update: expected 400 for negative ttl_seconds, got %d (%s)", rr2.Code, rr2.Body.String())
	}
}
