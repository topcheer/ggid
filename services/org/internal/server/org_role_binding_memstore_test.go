package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// (#578 R27) test double for OrgRoleBindingStore mirroring the SQL
// predicates of OrgRoleBindingPGStore (tenant+org scoped CRUD, Delete
// returns false when the (id, tenant, org) triple does not match).
type roleBindingMemStore struct {
	mu       sync.Mutex
	bindings map[string]*storedBinding // key: binding ID
}

type storedBinding struct {
	tenantID, orgID uuid.UUID
	b               *OrgRoleBinding
}

func newRoleBindingMemStore() *roleBindingMemStore {
	return &roleBindingMemStore{bindings: make(map[string]*storedBinding)}
}

func (m *roleBindingMemStore) Create(_ context.Context, tenantID, orgID uuid.UUID, b *OrgRoleBinding) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bindings[b.ID] = &storedBinding{tenantID: tenantID, orgID: orgID, b: b}
	return nil
}

func (m *roleBindingMemStore) List(_ context.Context, tenantID, orgID uuid.UUID, userID, roleID string) ([]*OrgRoleBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*OrgRoleBinding{}
	for _, sb := range m.bindings {
		if sb.tenantID != tenantID || sb.orgID != orgID {
			continue
		}
		if userID != "" && sb.b.UserID != userID {
			continue
		}
		if roleID != "" && sb.b.RoleID != roleID {
			continue
		}
		out = append(out, sb.b)
	}
	return out, nil
}

func (m *roleBindingMemStore) Delete(_ context.Context, tenantID, orgID uuid.UUID, bindingID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sb, ok := m.bindings[bindingID]
	if !ok || sb.tenantID != tenantID || sb.orgID != orgID {
		return false, nil
	}
	delete(m.bindings, bindingID)
	return true, nil
}

func (m *roleBindingMemStore) EnsureSchema(_ context.Context) error { return nil }

// seedDirect plants a binding bypassing Create (test setup for rows that
// must pre-exist under a different org).
func (m *roleBindingMemStore) seedDirect(tenantID, orgID uuid.UUID, b *OrgRoleBinding) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bindings[b.ID] = &storedBinding{tenantID: tenantID, orgID: orgID, b: b}
}

// unused guard: keep time import if OrgRoleBinding construction moves.
var _ = time.Now

// (#578 R27) unwired store: writes fail 503 honestly (never a vanishing
// 201), reads degrade to an empty list (R278 convention).
func TestOrgRoleBinding_NilStoreHonestContract(t *testing.T) {
	s := roleBindingServer94(t) // mem store injected; strip it for this pin
	s.SetRoleBindingStore(nil)
	tenant := "11111111-1111-1111-1111-111111111111"

	post := httptest.NewRequest(http.MethodPost,
		"/api/v1/organizations/00000000-0000-0000-0000-000000000001/role-bindings",
		strings.NewReader(`{"user_id":"22222222-2222-2222-2222-222222222222","role_id":"33333333-3333-3333-3333-333333333333"}`))
	post.Header.Set("X-Tenant-ID", tenant)
	post.Header.Set("X-Scopes", "tenant:admin")
	rr := httptest.NewRecorder()
	s.handleOrgRoleBindings(rr, post)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST on unwired store must 503, got %d: %s", rr.Code, rr.Body.String())
	}

	get := httptest.NewRequest(http.MethodGet,
		"/api/v1/organizations/00000000-0000-0000-0000-000000000001/role-bindings", nil)
	get.Header.Set("X-Tenant-ID", tenant)
	rr2 := httptest.NewRecorder()
	s.handleOrgRoleBindings(rr2, get)
	if rr2.Code != http.StatusOK || !strings.Contains(rr2.Body.String(), `"count":0`) {
		t.Fatalf("GET on unwired store must degrade to 200 empty, got %d: %s", rr2.Code, rr2.Body.String())
	}
}

// (#581 R28 sa-53) shape errors are 400s, not Postgres cast 500s.
func TestOrgRoleBinding_NonUUIDInputsAre400(t *testing.T) {
	s := roleBindingServer94(t)
	tenant := "11111111-1111-1111-1111-111111111111"

	get := httptest.NewRequest(http.MethodGet,
		"/api/v1/organizations/00000000-0000-0000-0000-000000000001/role-bindings?user_id=zzz", nil)
	get.Header.Set("X-Tenant-ID", tenant)
	rr := httptest.NewRecorder()
	s.handleOrgRoleBindings(rr, get)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("non-uuid user_id filter must 400, got %d: %s", rr.Code, rr.Body.String())
	}

	del := httptest.NewRequest(http.MethodDelete,
		"/api/v1/organizations/00000000-0000-0000-0000-000000000001/role-bindings?binding_id=not-a-uuid", nil)
	del.Header.Set("X-Tenant-ID", tenant)
	del.Header.Set("X-Scopes", "tenant:admin")
	rr2 := httptest.NewRecorder()
	s.handleOrgRoleBindings(rr2, del)
	if rr2.Code != http.StatusBadRequest {
		t.Fatalf("non-uuid binding_id must 400, got %d: %s", rr2.Code, rr2.Body.String())
	}
}

// (#604 R35) DB siblings carry LIMIT/OFFSET; this ordered list carried no
// cap until this round. Degraded read (nil pool -> empty, by explicit
// design at the store) stays non-error - pinned so the design intent is
// explicit rather than accidental.
func TestOrgRoleBindingStore_ListNilPoolDegradedEmpty(t *testing.T) {
	s := NewOrgRoleBindingPGStore(nil)
	out, err := s.List(context.Background(), uuid.New(), uuid.New(), "", "")
	if err != nil || len(out) != 0 {
		t.Fatalf("degraded read must be honest empty, got err=%v len=%d", err, len(out))
	}
}
