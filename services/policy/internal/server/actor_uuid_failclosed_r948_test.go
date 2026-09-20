package httpserver

// (#948 R55) uuid.Parse fail-closed nail: three policy-side actor extractions
// (handleAssignRole grantedBy, jitApprove/jitReject approverID) used to
// swallow the parse error and degrade to uuid.Nil, which voided the
// self-assignment guard (role_service.go), voided the JIT self-approval SoD
// guard, and wiped audit attribution. Mirrors identity user_roles_handler.go
// (#79 R36). Garbage/missing X-User-ID must now 400 BEFORE any write.

import (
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

// r948AssignReq mirrors assign575Req but lets the test control X-User-ID.
func r948AssignReq(t, roleID, userID uuid.UUID, actor string) *http.Request {
	req := assign575Req(t, roleID, userID)
	req.Header.Set("X-User-ID", actor)
	return req
}

// TestAssignRole_GarbageActorUUID400_R948: a federated-subject-style actor
// ("auth0|123456") must fail closed with 400 and zero user_roles writes.
func TestAssignRole_GarbageActorUUID400_R948(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, true)

	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, r948AssignReq(tenant, roleID, userID, "auth0|123456"))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("garbage X-User-ID must 400 (old contract: uuid.Nil voided the self-assignment guard), got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no user_roles write may happen on bad actor, got %d", ur.assigns)
	}
}

// TestAssignRole_MissingActorUUID400_R948: absent header must also 400.
func TestAssignRole_MissingActorUUID400_R948(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, _ := new575Server(role, true)

	req := assign575Req(tenant, roleID, userID)
	req.Header.Del("X-User-ID")
	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing X-User-ID must 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

// r948JIT builds a pending JIT request + server with the fake store.
func r948JIT(actorIsSelf bool, headerValue *string) (*HTTPServer, *fakeJITStore, *http.Request) {
	tenant := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	roleID, userID := uuid.New(), uuid.New()
	approver := uuid.New()
	if actorIsSelf {
		approver = userID
	}
	store := &fakeJITStore{status: "pending", req: &repository.JITRequest{
		ID: uuid.New(), TenantID: tenant, UserID: userID, RoleID: roleID,
		Status: "pending", DurationMin: 30,
	}}
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s := NewHTTPServer(
		service.NewRoleService(&f575RoleRepo{role: role}, nil, nil),
		service.NewPolicyService(&f575PolicyRepo{userInTenant: true}),
		&service.Evaluator{},
	)
	s.jitRepo = store

	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/jit/requests/"+store.req.ID.String()+"/approve", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	if headerValue != nil {
		req.Header.Set("X-User-ID", *headerValue)
	} else {
		req.Header.Set("X-User-ID", approver.String())
	}
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tenant}))
	return s, store, req
}

// TestJITApprove_GarbageActorUUID400_R948: unparseable approver must 400 with
// zero approvals (old contract: Nil approver slipped past the SoD guard and
// was recorded as the deciding actor).
func TestJITApprove_GarbageActorUUID400_R948(t *testing.T) {
	garbage := "not-a-uuid"
	s, store, req := r948JIT(false, &garbage)
	rr := httptest.NewRecorder()
	s.jitApprove(rr, req, store.req.ID)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("garbage X-User-ID on approve must 400, got %d: %s", rr.Code, rr.Body.String())
	}
	if store.approves != 0 {
		t.Fatalf("no approval may commit on bad actor, got %d", store.approves)
	}
}

// TestJITApprove_MissingActorUUID400_R948: absent header must 400.
func TestJITApprove_MissingActorUUID400_R948(t *testing.T) {
	s, store, req := r948JIT(false, nil)
	req.Header.Del("X-User-ID")
	rr := httptest.NewRecorder()
	s.jitApprove(rr, req, store.req.ID)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing X-User-ID on approve must 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestJITApprove_SelfApprovalStill403_R948: the SoD guard itself must keep
// firing for a VALID actor (regression leg - fail-closed must not break it).
func TestJITApprove_SelfApprovalStill403_R948(t *testing.T) {
	s, store, req := r948JIT(true, nil)
	rr := httptest.NewRecorder()
	s.jitApprove(rr, req, store.req.ID)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("self-approval must stay 403, got %d: %s", rr.Code, rr.Body.String())
	}
	if store.approves != 0 {
		t.Fatalf("self-approval must not commit, got %d", store.approves)
	}
}

// TestJITReject_GarbageActorUUID400_R948: same canon on the reject path
// (Reject stores the actor as decided_by attribution).
func TestJITReject_GarbageActorUUID400_R948(t *testing.T) {
	garbage := "auth0|999"
	s, store, req := r948JIT(false, &garbage)
	rr := httptest.NewRecorder()
	s.jitReject(rr, req, store.req.ID)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("garbage X-User-ID on reject must 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestAssignRole_SelfAssignmentStill403_R948 (sa-92 gap leg): with a VALID
// actor equal to the target user, the single-assign self-assignment guard in
// role_service.go must still fire 403 - fail-closed must not break it.
func TestAssignRole_SelfAssignmentStill403_R948(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, true)

	rr := httptest.NewRecorder()
	s.handleAssignRole(rr, r948AssignReq(tenant, roleID, userID, userID.String()))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("self-assignment must stay 403, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("self-assignment must not write, got %d", ur.assigns)
	}
}

// TestBulkAssign_GarbageActorUUID400_R948 (sa-92 gap): handleBulkAssign had
// the same swallowed-parse pattern; garbage X-User-ID must 400 with zero
// writes instead of voiding the per-item self-assignment guard with uuid.Nil.
func TestBulkAssign_GarbageActorUUID400_R948(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	roleID, userID := uuid.New(), uuid.New()
	role := &domain.Role{ID: roleID, Key: "custom:plain", TenantID: tenant}
	s, ur := new575Server(role, true)

	body := `{"user_ids":["` + userID.String() + `"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/roles/"+roleID.String()+"/assign/bulk", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", tenant.String())
	req.Header.Set("X-User-ID", "auth0|123456")

	rr := httptest.NewRecorder()
	s.handleBulkAssign(rr, req, roleID)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("garbage X-User-ID on bulk assign must 400, got %d: %s", rr.Code, rr.Body.String())
	}
	if ur.assigns != 0 {
		t.Fatalf("no bulk write may happen on bad actor, got %d", ur.assigns)
	}
}
