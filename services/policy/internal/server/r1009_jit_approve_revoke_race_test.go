package httpserver

// (#1009 R82) approve∥revoke interleaving pin: both admins win their own
// CAS (approve pending→active, revoke active→revoked), but the revoker's
// RevokeRoleTemporaryOnly runs BEFORE the approver's AssignRole lands - a
// 0-row no-op - so the binding would survive until expires_at with the
// request already revoked, invisible to the janitor (ListExpired only
// enumerates status='active'). The fix re-reads the status after
// AssignRole and reclaims the binding when the race was lost. These pins
// drive both legs end-to-end through the real handler.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/ggid/ggid/services/policy/internal/repository"
	"github.com/ggid/ggid/services/policy/internal/service"
	"github.com/google/uuid"
)

// r1009FlipStore keeps the fixture readable for the entry GetByID and the
// status checks, but flips the status every re-read AFTER the first call -
// exactly the concurrent-revoke shape between the CAS commit and the
// post-Assign re-read.
type r1009FlipStore struct {
	*fakeJITStore
	getCalls int
	flipped  string // "" = never flip (happy-path leg)
	getErr   error  // (#1011 R83) post-bind re-read error leg
}

func (f *r1009FlipStore) GetByID(ctx context.Context, id uuid.UUID) (*repository.JITRequest, error) {
	f.getCalls++
	if f.getErr != nil && f.getCalls >= 2 {
		return nil, f.getErr
	}
	if f.flipped != "" && f.getCalls >= 2 {
		cp := *f.req
		cp.Status = f.flipped
		return &cp, nil
	}
	// delegate to the embedded (transition-aware) fake so the happy-path leg
	// re-reads 'active' after Approve instead of the constructor snapshot.
	return f.fakeJITStore.GetByID(ctx, id)
}

// r1009UserRoleRepo counts Assign and RevokeTemporaryOnly.
type r1009UserRoleRepo struct {
	service.UserRoleRepo
	assigns, reclaims int
	revokeErr         error // (#1011 R83) reclaim-failure leg injection
}

func (f *r1009UserRoleRepo) Assign(_ context.Context, _ *domain.UserRole) error {
	f.assigns++
	return nil
}

func (f *r1009UserRoleRepo) RevokeTemporaryOnly(_ context.Context, _, _ uuid.UUID, _ domain.ScopeType, _ uuid.UUID) error {
	f.reclaims++
	return f.revokeErr
}

func r1009Approve(t *testing.T, flipped string, revokeErr error) (*httptest.ResponseRecorder, *r1009UserRoleRepo) {
	t.Helper()
	tenant := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	roleID, userID, approver := uuid.New(), uuid.New(), uuid.New()
	store := &r1009FlipStore{fakeJITStore: &fakeJITStore{status: "pending"}, flipped: flipped}
	store.req = &repository.JITRequest{
		ID: uuid.New(), TenantID: tenant, UserID: userID, RoleID: roleID,
		Status: "pending", DurationMin: 30,
	}
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	userRoleRepo := &r1009UserRoleRepo{revokeErr: revokeErr}
	s := NewHTTPServer(
		service.NewRoleService(&f575RoleRepo{role: role}, nil, userRoleRepo),
		service.NewPolicyService(&f575PolicyRepo{userInTenant: true}),
		&service.Evaluator{},
	)
	s.jitRepo = store

	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/jit/requests/"+store.req.ID.String()+"/approve", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	req.Header.Set("X-User-ID", approver.String()) // != userID: no self-approval
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tenant}))

	rr := httptest.NewRecorder()
	s.jitApprove(rr, req, store.req.ID)
	return rr, userRoleRepo
}

// Concurrent revoke won the race: the binding just created by AssignRole
// must be reclaimed (RevokeRoleTemporaryOnly once), the caller gets 409 (not
// a fabricated 200 active), and the audit records failure.
func TestJITApprove_RevokeDuringApproval_ReclaimsBinding_409_R1009(t *testing.T) {
	rr, repo := r1009Approve(t, "revoked", nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("mid-approval revoke must 409, got %d: %s", rr.Code, rr.Body.String())
	}
	if repo.assigns != 1 {
		t.Fatalf("AssignRole must have run exactly once before the flip was detected, got %d", repo.assigns)
	}
	if repo.reclaims != 1 {
		t.Fatalf("the orphan binding must be reclaimed exactly once, got %d reclaims", repo.reclaims)
	}
}

// No interleave: the post-Assign re-read still sees 'active' - the happy
// path is untouched (200, no reclaim, no double assign).
func TestJITApprove_NoInterleave_200_NoReclaim_R1009(t *testing.T) {
	rr, repo := r1009Approve(t, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("uninterrupted approve must stay 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if repo.reclaims != 0 {
		t.Fatalf("no interleave means no reclaim, got %d", repo.reclaims)
	}
	if repo.assigns != 1 {
		t.Fatalf("exactly one assign expected, got %d", repo.assigns)
	}
}

// (#1011 R83) reclaim-failure leg: the request flipped off 'active' AND the
// reclaim itself failed - the 409 wording must NOT claim "reclaimed" (the
// old fixed message told the client no manual action was needed while the
// log demanded exactly that); the failure audit still fires.
func TestJITApprove_ReclaimFailure_Honest409Wording_R1011(t *testing.T) {
	rr, repo := r1009Approve(t, "revoked", errors.New("db jitter"))
	if rr.Code != http.StatusConflict {
		t.Fatalf("mid-approval revoke must still 409, got %d: %s", rr.Code, rr.Body.String())
	}
	if repo.reclaims != 1 {
		t.Fatalf("reclaim must have been attempted once, got %d", repo.reclaims)
	}
	body := rr.Body.String()
	if strings.Contains(body, "reclaimed") {
		t.Fatalf("failed reclaim must not claim success: %s", body)
	}
	if !strings.Contains(body, "manual revocation") {
		t.Fatalf("failed reclaim must direct manual action: %s", body)
	}
}

// (#1011 R83) post-bind re-read error leg: the binding stands on our own CAS
// result - 200 active, not a speculative 409 (the reclaim never runs).
func TestJITApprove_ReReadError_StandsOnCAS_200_R1011(t *testing.T) {
	tenant := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	roleID, userID, approver := uuid.New(), uuid.New(), uuid.New()
	store := &r1009FlipStore{
		fakeJITStore: &fakeJITStore{status: "pending"},
		getErr:       errors.New("transient read failure"),
	}
	store.req = &repository.JITRequest{
		ID: uuid.New(), TenantID: tenant, UserID: userID, RoleID: roleID,
		Status: "pending", DurationMin: 30,
	}
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	userRoleRepo := &r1009UserRoleRepo{}
	s := NewHTTPServer(
		service.NewRoleService(&f575RoleRepo{role: role}, nil, userRoleRepo),
		service.NewPolicyService(&f575PolicyRepo{userInTenant: true}),
		&service.Evaluator{},
	)
	s.jitRepo = store

	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/jit/requests/"+store.req.ID.String()+"/approve", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	req.Header.Set("X-User-ID", approver.String())
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tenant}))

	rr := httptest.NewRecorder()
	s.jitApprove(rr, req, store.req.ID)
	if rr.Code != http.StatusOK {
		t.Fatalf("read error must stand on the CAS result (200), got %d: %s", rr.Code, rr.Body.String())
	}
	if userRoleRepo.reclaims != 0 {
		t.Fatalf("read error must not trigger a speculative reclaim, got %d", userRoleRepo.reclaims)
	}
	if userRoleRepo.assigns != 1 {
		t.Fatalf("assign must have happened once, got %d", userRoleRepo.assigns)
	}
}
