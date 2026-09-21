package httpserver

// (#1003 R79) JIT state-machine CAS visibility: Approve/Reject/Revoke/
// MarkExpired all carried SQL CAS guards (AND status='pending'/'active')
// but discarded the CommandTag - a 0-row loser of the read-decide-write
// race was indistinguishable from success. The approve loser granted the
// role a SECOND time (double privilege binding); the reject loser answered
// 200 "rejected" for a request a concurrent approve had already activated
// (authorization-state lie); the janitor faked jit.expired success over a
// manually revoked request. These pins drive the loser legs end-to-end.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/repository"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
)

// casLoserStore reports every state transition as a 0-row loser (the
// concurrent-winner shape) while keeping the fixture request readable.
type casLoserStore struct {
	*fakeJITStore
}

func (c *casLoserStore) Approve(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ time.Time) (bool, error) {
	return false, nil
}
func (c *casLoserStore) Reject(_ context.Context, _ uuid.UUID, _ uuid.UUID) (bool, error) {
	return false, nil
}
func (c *casLoserStore) Revoke(_ context.Context, _ uuid.UUID, _ string) (bool, error) {
	return false, nil
}
func (c *casLoserStore) MarkExpired(_ context.Context, _, _ uuid.UUID) (bool, error) {
	return false, nil
}

// ListExpired surfaces the fixture request so the janitor actually enters
// the loop and reaches the (losing) MarkExpired leg - without this the
// embedded fake returns (nil, nil) and the janitor pin is vacuous.
func (c *casLoserStore) ListExpired(_ context.Context) ([]*repository.JITRequest, error) {
	return []*repository.JITRequest{c.req}, nil
}

func r1003Server(t *testing.T, store *casLoserStore, assignRepo *r847AssignRepo) *HTTPServer {
	t.Helper()
	tenant := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	roleID := uuid.New()
	store.req = &repository.JITRequest{
		ID: uuid.New(), TenantID: tenant, UserID: uuid.New(), RoleID: roleID,
		Status: "pending", DurationMin: 30,
	}
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s := NewHTTPServer(
		service.NewRoleService(&f575RoleRepo{role: role}, nil, assignRepo),
		service.NewPolicyService(&f575PolicyRepo{userInTenant: true}),
		&service.Evaluator{},
	)
	s.jitRepo = store
	return s
}

func r1003Req(t *testing.T, method, path, userID string) *http.Request {
	t.Helper()
	tenant := "22222222-2222-2222-2222-222222222222"
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("X-Scopes", "platform:admin")
	req.Header.Set("X-User-ID", userID)
	return req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: uuid.MustParse(tenant)}))
}

// Approve loser: 409, and crucially AssignRole NEVER runs (no double
// privilege binding from the loser of the race).
func TestJITApprove_CASLoser_409_NoDoubleAssign_R1003(t *testing.T) {
	store := &casLoserStore{fakeJITStore: &fakeJITStore{status: "pending"}}
	assignRepo := &r847AssignRepo{}
	s := r1003Server(t, store, assignRepo)

	req := r1003Req(t, http.MethodPost, "/api/v1/policies/jit/requests/"+store.req.ID.String()+"/approve", uuid.New().String())
	rr := httptest.NewRecorder()
	s.jitApprove(rr, req, store.req.ID)

	if rr.Code != http.StatusConflict {
		t.Fatalf("CAS loser must 409, got %d: %s", rr.Code, rr.Body.String())
	}
	if assignRepo.assigns != 0 {
		t.Fatalf("loser must NOT AssignRole (double privilege binding), got %d assigns", assignRepo.assigns)
	}
	if store.approves != 0 {
		t.Fatalf("fixture corruption: store reports %d approvals", store.approves)
	}
}

// Reject loser: 409 - the caller learns the request was NOT rejected
// instead of receiving a fabricated 200 {"status":"rejected"}.
func TestJITReject_CASLoser_409_R1003(t *testing.T) {
	store := &casLoserStore{fakeJITStore: &fakeJITStore{status: "pending"}}
	s := r1003Server(t, store, &r847AssignRepo{})

	req := r1003Req(t, http.MethodPost, "/api/v1/policies/jit/requests/"+store.req.ID.String()+"/reject", uuid.New().String())
	rr := httptest.NewRecorder()
	s.jitReject(rr, req, store.req.ID)

	if rr.Code != http.StatusConflict {
		t.Fatalf("CAS loser must 409, got %d: %s", rr.Code, rr.Body.String())
	}
}

// Revoke loser: 409 - no binding revocation, no fake success audit.
func TestJITRevoke_CASLoser_409_R1003(t *testing.T) {
	store := &casLoserStore{fakeJITStore: &fakeJITStore{status: "active"}}
	s := r1003Server(t, store, &r847AssignRepo{})

	req := r1003Req(t, http.MethodPost, "/api/v1/policies/jit/requests/"+store.req.ID.String()+"/revoke", uuid.New().String())
	req.Body = io.NopCloser(strings.NewReader(`{"reason":"admin cleanup"}`))
	rr := httptest.NewRecorder()
	s.jitRevoke(rr, req, store.req.ID)

	if rr.Code != http.StatusConflict {
		t.Fatalf("CAS loser must 409, got %d: %s", rr.Code, rr.Body.String())
	}
}

// Janitor MarkExpired loser (manual revoke won the race): the sweep path
// completes without panicking, drives the loser leg for real (ListExpired
// returns the fixture), and leaves the fixture untouched.
func TestJITJanitor_CASLoser_SkipsCleanly_R1003(t *testing.T) {
	store := &casLoserStore{fakeJITStore: &fakeJITStore{status: "active"}}
	s := r1003Server(t, store, &r847AssignRepo{})

	// s.roleSvc == nil path exercises the pure mark loop.
	s.roleSvc = nil
	cleanupExpiredJIT(s, context.Background())
	if store.status != "active" {
		t.Fatalf("loser must not mutate status, got %q", store.status)
	}
	if store.req == nil {
		t.Fatal("fixture request must remain readable after the sweep")
	}
}
