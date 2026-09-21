package httpserver

// (#847 R56) approve-side mirror of #179: jitApprove used to swallow the
// AssignRole error after jitRepo.Approve had already committed status=
// 'active' - the caller got 200 {"status":"active"} and a success audit
// event while the user held ZERO role bindings, and no janitor ever
// replayed the drift. The fix reverts the request to pending, audits
// failure and returns 500.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/repository"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
)

// fakeJITStore records transitions without a pool (#847 seam).
type fakeJITStore struct {
	req                   *repository.JITRequest
	status                string
	approveErr, revertErr error
	approves, reverts     int
}

func (f *fakeJITStore) Create(_ context.Context, _ *repository.JITRequest) error { return nil }
func (f *fakeJITStore) List(_ context.Context, _ uuid.UUID, _ string, _ *uuid.UUID) ([]*repository.JITRequest, error) {
	return nil, nil
}
func (f *fakeJITStore) GetByID(_ context.Context, _ uuid.UUID) (*repository.JITRequest, error) {
	if f.req == nil {
		return nil, nil
	}
	// (#1009 R82) reflect transitions: Approve flips f.status to 'active'
	// and RevertToPending back to 'pending' - a re-read after those calls
	// (e.g. the approve∥revoke interleave check) must see the new state,
	// not the constructor snapshot.
	cp := *f.req
	cp.Status = f.status
	return &cp, nil
}
func (f *fakeJITStore) Approve(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ time.Time) (bool, error) {
	if f.approveErr == nil {
		f.status = "active"
		f.approves++
	}
	return true, f.approveErr // (#1003 R79) CAS seam: winner reports affected
}
func (f *fakeJITStore) Reject(_ context.Context, _ uuid.UUID, _ uuid.UUID) (bool, error) {
	return true, nil // (#1003 R79)
}
func (f *fakeJITStore) Revoke(_ context.Context, _ uuid.UUID, _ string) (bool, error) {
	return true, nil // (#1003 R79)
}
func (f *fakeJITStore) ListExpired(_ context.Context) ([]*repository.JITRequest, error) {
	return nil, nil
}
func (f *fakeJITStore) MarkExpired(_ context.Context, _, _ uuid.UUID) (bool, error) {
	return true, nil // (#1003 R79)
}
func (f *fakeJITStore) RevertToPending(_ context.Context, _ uuid.UUID) error {
	if f.revertErr == nil {
		f.status = "pending"
		f.reverts++
	}
	return f.revertErr
}

// r847AssignRepo lets role resolution succeed but Assign fail on demand.
type r847AssignRepo struct {
	service.UserRoleRepo
	assigns int
	err     error
}

func (f *r847AssignRepo) Assign(_ context.Context, _ *domain.UserRole) error {
	f.assigns++
	return f.err
}

func r847Approve(t *testing.T, assignErr error) (*httptest.ResponseRecorder, *fakeJITStore, *r847AssignRepo) {
	t.Helper()
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID, approver := uuid.New(), uuid.New(), uuid.New()
	store := &fakeJITStore{status: "pending", req: &repository.JITRequest{
		ID: uuid.New(), TenantID: tenant, UserID: userID, RoleID: roleID,
		Status: "pending", DurationMin: 30,
	}}
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	assignRepo := &r847AssignRepo{err: assignErr}
	s := NewHTTPServer(
		service.NewRoleService(&f575RoleRepo{role: role}, nil, assignRepo),
		service.NewPolicyService(&f575PolicyRepo{userInTenant: true}),
		&service.Evaluator{},
	)
	s.jitRepo = store

	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/jit/requests/"+store.req.ID.String()+"/approve", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	req.Header.Set("X-User-ID", approver.String()) // != userID: no self-approval
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tenant}))

	rr := httptest.NewRecorder()
	s.jitApprove(rr, req, store.req.ID)
	return rr, store, assignRepo
}

func TestJITApprove_AssignFailure_RevertsToPending_R847(t *testing.T) {
	rr, store, assignRepo := r847Approve(t, errors.New("db jitter"))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("AssignRole failure must 500, got %d: %s", rr.Code, rr.Body.String())
	}
	if store.status != "pending" {
		t.Fatalf("request must be reverted to pending, got status=%q (approves=%d reverts=%d)", store.status, store.approves, store.reverts)
	}
	if store.reverts != 1 {
		t.Fatalf("exactly one revert expected, got %d", store.reverts)
	}
	if assignRepo.assigns != 1 {
		t.Fatalf("AssignRole attempted once, got %d", assignRepo.assigns)
	}
}

func TestJITApprove_AssignSuccess_NoRevert_R847(t *testing.T) {
	rr, store, _ := r847Approve(t, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("happy path must stay 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if store.status != "active" || store.reverts != 0 {
		t.Fatalf("no revert on success: status=%q reverts=%d", store.status, store.reverts)
	}
}
