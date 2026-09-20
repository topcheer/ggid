package service

import (
	"context"
	"testing"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/policy/internal/domain"
	"github.com/google/uuid"
)

// --- Mocks ---

type mockRoleRepo struct {
	roles     map[uuid.UUID]*domain.Role
	createErr error
	getErr    error
	updateErr error
	deleteErr error
	grantErr  error
	revokeErr error
	listErr   error
	permErr   error
}

func (m *mockRoleRepo) Create(_ context.Context, r *domain.Role) error {
	if m.createErr != nil {
		return m.createErr
	}
	if m.roles == nil {
		m.roles = map[uuid.UUID]*domain.Role{}
	}
	r.ID = uuid.New()
	r.CreatedAt = time.Now()
	m.roles[r.ID] = r
	return nil
}
func (m *mockRoleRepo) GetByID(_ context.Context, id uuid.UUID, tenantID uuid.UUID) (*domain.Role, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	if r, ok := m.roles[id]; ok {
		if r.TenantID == tenantID || tenantID == uuid.Nil {
			return r, nil
		}
	}
	return nil, errors.NotFound("role", id.String())
}

// (#540 B4 R313) batched variant mirroring the real repo: derived from the
// seeded roles map so the skip-not-error semantics stay testable.
func (m *mockRoleRepo) GetByIDs(_ context.Context, ids []uuid.UUID, tenantID uuid.UUID) (map[uuid.UUID]bool, error) {
	owned := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if r, ok := m.roles[id]; ok && r.TenantID == tenantID {
			owned[id] = true
		}
	}
	return owned, nil
}
func (m *mockRoleRepo) ListByTenant(_ context.Context, tid uuid.UUID, limit, offset int) ([]*domain.Role, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	var res []*domain.Role
	n := 0
	for _, r := range m.roles {
		if r.TenantID == tid {
			if n >= offset && len(res) < limit {
				res = append(res, r)
			}
			n++
		}
	}
	return res, nil
}
func (m *mockRoleRepo) Update(_ context.Context, r *domain.Role, tenantID uuid.UUID) error {
	if m.updateErr != nil {
		return m.updateErr
	}
	if r.TenantID == tenantID || tenantID == uuid.Nil {
		m.roles[r.ID] = r
	}
	return nil
}
func (m *mockRoleRepo) Delete(_ context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}
	if r, ok := m.roles[id]; ok {
		if r.TenantID == tenantID || tenantID == uuid.Nil {
			delete(m.roles, id)
			return nil
		}
	}
	return errors.NotFound("role", id.String())
}
func (m *mockRoleRepo) GrantPermissions(_ context.Context, _ uuid.UUID, ids []uuid.UUID, _ map[string]any) (int, error) {
	if m.grantErr != nil {
		return 0, m.grantErr
	}
	return len(ids), nil // (#987 R68) honest fake: grants everything requested
}
func (m *mockRoleRepo) RevokePermissions(_ context.Context, _ uuid.UUID, _ []uuid.UUID) error {
	return m.revokeErr
}
func (m *mockRoleRepo) GetRolePermissions(_ context.Context, _ []uuid.UUID, _ uuid.UUID) ([]*domain.Permission, error) {
	return nil, nil
}
func (m *mockRoleRepo) GetAncestorChain(_ context.Context, _ []uuid.UUID, _ uuid.UUID) ([]uuid.UUID, error) {
	return nil, nil
}

// (#632 R45) CountChildren joined the RoleRepo interface (COUNT pushdown).
func (m *mockRoleRepo) CountChildren(_ context.Context, _ uuid.UUID, _ uuid.UUID) (int, error) {
	return 0, nil
}

type mockPermRepo struct {
	perms     map[uuid.UUID]*domain.Permission
	createErr error
	listErr   error
}

func (m *mockPermRepo) Create(_ context.Context, p *domain.Permission) error {
	if m.createErr != nil {
		return m.createErr
	}
	if m.perms == nil {
		m.perms = map[uuid.UUID]*domain.Permission{}
	}
	p.ID = uuid.New()
	m.perms[p.ID] = p
	return nil
}
func (m *mockPermRepo) ListByTenant(_ context.Context, tid uuid.UUID, limit, offset int) ([]*domain.Permission, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	var res []*domain.Permission
	n := 0
	for _, p := range m.perms {
		if p.TenantID == tid {
			if n >= offset && len(res) < limit {
				res = append(res, p)
			}
			n++
		}
	}
	return res, nil
}

type mockUserRoleRepo struct {
	assignments []*domain.UserRole
	assignErr   error
	revokeErr   error
}

func (m *mockUserRoleRepo) Assign(_ context.Context, ur *domain.UserRole) error {
	if m.assignErr != nil {
		return m.assignErr
	}
	m.assignments = append(m.assignments, ur)
	return nil
}
func (m *mockUserRoleRepo) Revoke(_ context.Context, _, _ uuid.UUID, _ domain.ScopeType, _ uuid.UUID) error {
	return m.revokeErr
}

func (m *mockUserRoleRepo) RevokeTemporaryOnly(_ context.Context, _, _ uuid.UUID, _ domain.ScopeType, _ uuid.UUID) error {
	return m.revokeErr
}
func (m *mockUserRoleRepo) ListByUser(_ context.Context, uid uuid.UUID) ([]*domain.UserRole, error) {
	var res []*domain.UserRole
	for _, a := range m.assignments {
		if a.UserID == uid {
			res = append(res, a)
		}
	}
	return res, nil
}

type mockPolicyRepo struct {
	policies         map[uuid.UUID]*domain.Policy
	createErr        error
	getErr           error
	deleteErr        error
	attachErr        error
	detachErr        error
	listErr          error
	principalMissing bool
}

func (m *mockPolicyRepo) Create(_ context.Context, p *domain.Policy) error {
	if m.createErr != nil {
		return m.createErr
	}
	if m.policies == nil {
		m.policies = map[uuid.UUID]*domain.Policy{}
	}
	p.ID = uuid.New()
	m.policies[p.ID] = p
	return nil
}

func (m *mockPolicyRepo) Update(_ context.Context, p *domain.Policy) error {
	if m.policies == nil {
		m.policies = map[uuid.UUID]*domain.Policy{}
	}
	if _, ok := m.policies[p.ID]; !ok {
		return errors.NotFound("policy", p.ID.String())
	}
	m.policies[p.ID] = p
	return nil
}

func (m *mockPolicyRepo) GetByID(_ context.Context, _ uuid.UUID, id uuid.UUID) (*domain.Policy, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	if p, ok := m.policies[id]; ok {
		return p, nil
	}
	return nil, errors.NotFound("policy", id.String())
}
func (m *mockPolicyRepo) ListByTenant(_ context.Context, tid uuid.UUID, limit, offset int) ([]*domain.Policy, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	var res []*domain.Policy
	n := 0
	for _, p := range m.policies {
		if p.TenantID == tid {
			if n >= offset && len(res) < limit {
				res = append(res, p)
			}
			n++
		}
	}
	return res, nil
}
func (m *mockPolicyRepo) Delete(_ context.Context, _ uuid.UUID, id uuid.UUID) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.policies, id)
	return nil
}
func (m *mockPolicyRepo) AttachPolicy(_ context.Context, _ *domain.PolicyAttachment) error {
	return m.attachErr
}
func (m *mockPolicyRepo) DetachPolicy(_ context.Context, _ uuid.UUID, _ domain.PrincipalType, _ uuid.UUID) error {
	return m.detachErr
}

// (#62 R30) Default: principal is assumed tenant-local so existing
// attach/detach service tests keep exercising their original paths.
func (m *mockPolicyRepo) PrincipalExistsInTenant(_ context.Context, _ uuid.UUID, _ domain.PrincipalType, _ uuid.UUID) (bool, error) {
	return !m.principalMissing, nil
}

// ===== RoleService tests =====

func TestRoleService_CreateRole(t *testing.T) {
	// (R155) the create path now validates parent existence + same-tenant
	// (mirroring SetParent), so the parent must be seeded first.
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{}}
	pid := uuid.New()
	repo.roles[pid] = &domain.Role{ID: pid, TenantID: uuid.Nil, Key: "base", Name: "Base"}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	// (#78 R36) "admin" is now a reserved key (042 admin_rows match); use a
	// non-reserved key. Reserved-key rejection is covered separately below.
	r, err := svc.CreateRole(context.Background(), uuid.Nil, "helpdesk", "Helpdesk", "desc", &pid)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == uuid.Nil {
		t.Error("nil ID")
	}
	if *r.ParentRoleID != pid {
		t.Error("parent mismatch")
	}
}

func TestRoleService_CreateRole_CrossTenantParentRejected(t *testing.T) {
	// (R155, sa-7/9) parent_role_id from another tenant must be rejected at
	// create time - the recursive ancestor CTE has no tenant filter in its
	// recursive arm, so a foreign parent feeds foreign role IDs into ABAC
	// policy matching.
	otherTenant := uuid.New()
	pid := uuid.New()
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
		pid: {ID: pid, TenantID: otherTenant, Key: "foreign", Name: "Foreign"},
	}}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	_, err := svc.CreateRole(context.Background(), uuid.Nil, "child", "Child", "", &pid)
	if err == nil {
		t.Fatal("cross-tenant parent must be rejected at create")
	}
}

func TestRoleService_CreateRole_UnknownParentRejected(t *testing.T) {
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{}}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	pid := uuid.New()
	_, err := svc.CreateRole(context.Background(), uuid.Nil, "child", "Child", "", &pid)
	if err == nil {
		t.Fatal("nonexistent parent must be rejected at create")
	}
}

func TestRoleService_CreateRole_NoParent(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	r, err := svc.CreateRole(context.Background(), uuid.Nil, "v", "V", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.ParentRoleID != nil {
		t.Error("expected nil parent")
	}
}

func TestRoleService_CreateRole_Error(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{createErr: errors.New(errors.ErrInternal, "x")}, &mockPermRepo{}, &mockUserRoleRepo{})
	_, err := svc.CreateRole(context.Background(), uuid.Nil, "k", "n", "", nil)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestRoleService_GetRole(t *testing.T) {
	repo := &mockRoleRepo{}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	c, _ := svc.CreateRole(context.Background(), uuid.Nil, "editor", "Editor", "", nil)
	g, err := svc.GetRole(context.Background(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Key != "editor" {
		t.Error("key mismatch")
	}
}

func TestRoleService_GetRole_NotFound(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	_, err := svc.GetRole(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestRoleService_ListRoles(t *testing.T) {
	repo := &mockRoleRepo{}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	tid := uuid.New()
	for i := 0; i < 3; i++ {
		svc.CreateRole(context.Background(), tid, "r", "R", "", nil)
	}
	roles, err := svc.ListRoles(context.Background(), tid, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(roles) != 3 {
		t.Errorf("got %d", len(roles))
	}
}

func TestRoleService_ListRoles_DefaultPageSize(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	r, err := svc.ListRoles(context.Background(), uuid.New(), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(r) > 50 {
		t.Error("should cap at 50")
	}
}

func TestRoleService_UpdateRole(t *testing.T) {
	repo := &mockRoleRepo{}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	c, _ := svc.CreateRole(context.Background(), uuid.Nil, "old", "Old", "", nil)
	n := "New"
	u, err := svc.UpdateRole(context.Background(), c.ID, &n, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "New" {
		t.Error("name not updated")
	}
}

func TestRoleService_UpdateRole_NotFound(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	n := "x"
	_, err := svc.UpdateRole(context.Background(), uuid.New(), &n, nil, nil)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestRoleService_DeleteRole(t *testing.T) {
	repo := &mockRoleRepo{}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	c, _ := svc.CreateRole(context.Background(), uuid.Nil, "t", "T", "", nil)
	if err := svc.DeleteRole(context.Background(), c.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRoleService_DeleteRole_SystemRole(t *testing.T) {
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{}}
	sr := &domain.Role{ID: uuid.New(), SystemRole: true}
	repo.roles[sr.ID] = sr
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	if err := svc.DeleteRole(context.Background(), sr.ID); err == nil {
		t.Fatal("expected error")
	}
}

func TestRoleService_DeleteRole_NotFound(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	if err := svc.DeleteRole(context.Background(), uuid.New()); err == nil {
		t.Fatal("expected error")
	}
}

func TestRoleService_AssignRole(t *testing.T) {
	repo := &mockRoleRepo{}
	ur := &mockUserRoleRepo{}
	svc := NewRoleService(repo, &mockPermRepo{}, ur)
	tenantID := uuid.New() // role and assignment scope must share the tenant (RBAC R9 P0-2)
	r, _ := svc.CreateRole(context.Background(), tenantID, "e", "E", "", nil)
	err := svc.AssignRole(context.Background(), uuid.New(), r.ID, domain.ScopeOrganization, tenantID, uuid.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
}

func TestRoleService_AssignRole_RoleNotFound(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	err := svc.AssignRole(context.Background(), uuid.New(), uuid.New(), domain.ScopeGlobal, uuid.Nil, uuid.New(), nil)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestRoleService_RevokeRole(t *testing.T) {
	tenantID := uuid.New()
	roleID := uuid.New()
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{roleID: {ID: roleID, TenantID: tenantID}}}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	if err := svc.RevokeRole(context.Background(), uuid.New(), roleID, domain.ScopeOrganization, tenantID); err != nil {
		t.Fatal(err)
	}
}

func TestRoleService_ListUserRoles(t *testing.T) {
	repo := &mockRoleRepo{}
	ur := &mockUserRoleRepo{}
	svc := NewRoleService(repo, &mockPermRepo{}, ur)
	tenantID := uuid.New()
	r, _ := svc.CreateRole(context.Background(), tenantID, "r", "R", "", nil)
	uid := uuid.New()
	// Pass tenantID as scopeID so the cross-tenant check passes.
	svc.AssignRole(context.Background(), uid, r.ID, domain.ScopeOrganization, tenantID, uuid.New(), nil)
	list, err := svc.ListUserRoles(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("got %d", len(list))
	}
}

func TestRoleService_CreatePermission(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	p, err := svc.CreatePermission(context.Background(), &domain.Permission{TenantID: uuid.New(), Key: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == uuid.Nil {
		t.Error("nil ID")
	}
}

func TestRoleService_CreatePermission_Error(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{createErr: errors.New(errors.ErrInternal, "x")}, &mockUserRoleRepo{})
	_, err := svc.CreatePermission(context.Background(), &domain.Permission{Key: "k"})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestRoleService_ListPermissions(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, &mockUserRoleRepo{})
	tid := uuid.New()
	for i := 0; i < 3; i++ {
		svc.CreatePermission(context.Background(), &domain.Permission{TenantID: tid, Key: "k"})
	}
	p, err := svc.ListPermissions(context.Background(), tid, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 3 {
		t.Errorf("got %d", len(p))
	}
}

func TestRoleService_GrantPermissions(t *testing.T) {
	// (#891 R30) the nil-tenant fast path is denied; success requires a
	// tenant context matching the role's tenant.
	tenantID := uuid.New()
	roleID := uuid.New()
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
		roleID: {ID: roleID, TenantID: tenantID, Key: "test", Name: "Test"},
	}}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: tenantID})
	if _, err := svc.GrantPermissionsToRole(ctx, roleID, []uuid.UUID{uuid.New()}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GrantPermissionsToRole(context.Background(), roleID, []uuid.UUID{uuid.New()}); err == nil {
		t.Fatal("expected permission denied without tenant context")
	}
}

func TestRoleService_RevokePermissions(t *testing.T) {
	// (#891 R30) tenant context required; the propagate-error leg needs it too.
	tenantID := uuid.New()
	roleID := uuid.New()
	repo := &mockRoleRepo{
		roles: map[uuid.UUID]*domain.Role{
			roleID: {ID: roleID, TenantID: tenantID, Key: "test", Name: "Test"},
		},
		revokeErr: errors.New(errors.ErrInternal, "fail"),
	}
	svc := NewRoleService(repo, &mockPermRepo{}, &mockUserRoleRepo{})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: tenantID})
	if err := svc.RevokePermissionsFromRole(ctx, roleID, []uuid.UUID{uuid.New()}); err == nil {
		t.Fatal("expected error")
	}
}

// ===== PolicyService tests =====

func TestPolicyService_CreatePolicy(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{})
	p, err := svc.CreatePolicy(context.Background(), &domain.Policy{TenantID: uuid.New(), Effect: domain.EffectAllow})
	if err != nil {
		t.Fatal(err)
	}
	if p.ID == uuid.Nil {
		t.Error("nil ID")
	}
}

func TestPolicyService_CreatePolicy_DenyPriority(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{})
	p, err := svc.CreatePolicy(context.Background(), &domain.Policy{TenantID: uuid.New(), Effect: domain.EffectDeny})
	if err != nil {
		t.Fatal(err)
	}
	if p.Priority != 100 {
		t.Errorf("got %d", p.Priority)
	}
}

func TestPolicyService_CreatePolicy_InvalidEffect(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{})
	_, err := svc.CreatePolicy(context.Background(), &domain.Policy{Effect: "bad"})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestPolicyService_CreatePolicy_Error(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{createErr: errors.New(errors.ErrInternal, "x")})
	_, err := svc.CreatePolicy(context.Background(), &domain.Policy{Effect: domain.EffectAllow})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestPolicyService_GetPolicy(t *testing.T) {
	repo := &mockPolicyRepo{}
	svc := NewPolicyService(repo)
	c, _ := svc.CreatePolicy(context.Background(), &domain.Policy{Effect: domain.EffectAllow})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
	_, err := svc.GetPolicy(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPolicyService_GetPolicy_NotFound(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
	_, err := svc.GetPolicy(ctx, uuid.New())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestPolicyService_ListPolicies(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{})
	tid := uuid.New()
	for i := 0; i < 3; i++ {
		svc.CreatePolicy(context.Background(), &domain.Policy{TenantID: tid, Effect: domain.EffectAllow})
	}
	p, err := svc.ListPolicies(context.Background(), tid, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 3 {
		t.Errorf("got %d", len(p))
	}
}

func TestPolicyService_ListPolicies_DefaultPageSize(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{})
	p, err := svc.ListPolicies(context.Background(), uuid.New(), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) > 50 {
		t.Error("should cap at 50")
	}
}

func TestPolicyService_DeletePolicy(t *testing.T) {
	repo := &mockPolicyRepo{}
	svc := NewPolicyService(repo)
	c, _ := svc.CreatePolicy(context.Background(), &domain.Policy{Effect: domain.EffectAllow})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
	if err := svc.DeletePolicy(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyService_AttachPolicy(t *testing.T) {
	repo := &mockPolicyRepo{}
	svc := NewPolicyService(repo)
	p, _ := svc.CreatePolicy(context.Background(), &domain.Policy{Effect: domain.EffectAllow})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
	if err := svc.AttachPolicy(ctx, p.ID, domain.PrincipalUser, uuid.New()); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyService_AttachPolicy_NotFound(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
	if err := svc.AttachPolicy(ctx, uuid.New(), domain.PrincipalUser, uuid.New()); err == nil {
		t.Fatal("expected error")
	}
}

func TestPolicyService_DetachPolicy(t *testing.T) {
	policyID := uuid.New()
	tenantID := uuid.New()
	repo := &mockPolicyRepo{policies: map[uuid.UUID]*domain.Policy{policyID: {ID: policyID, TenantID: tenantID}}}
	svc := NewPolicyService(repo)
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: tenantID})
	if err := svc.DetachPolicy(ctx, policyID, domain.PrincipalRole, uuid.New()); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyService_DetachPolicy_Error(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{detachErr: errors.New(errors.ErrInternal, "x")})
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: uuid.New()})
	if err := svc.DetachPolicy(ctx, uuid.New(), domain.PrincipalRole, uuid.New()); err == nil {
		t.Fatal("expected error")
	}
}

func TestGetRolePermissions_Success(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, nil)
	r, err := svc.CreateRole(context.Background(), uuid.Nil, "p", "P", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.GetRolePermissions(context.Background(), r.ID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestListPolicies_RepoError(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{listErr: errors.New(errors.ErrInternal, "db error")})
	_, err := svc.ListPolicies(context.Background(), uuid.New(), 1, 10)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestListPermissions_Error(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{listErr: errors.New(errors.ErrInternal, "db error")}, nil)
	_, err := svc.ListPermissions(context.Background(), uuid.New(), 1, 50)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestListRoles_Error(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{listErr: errors.New(errors.ErrInternal, "db error")}, &mockPermRepo{}, nil)
	_, err := svc.ListRoles(context.Background(), uuid.New(), 50, 0)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCreateRole_Error(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{createErr: errors.New(errors.ErrInternal, "db error")}, &mockPermRepo{}, nil)
	_, err := svc.CreateRole(context.Background(), uuid.Nil, "test", "test", "", nil)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestDeleteRole_Error(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{deleteErr: errors.New(errors.ErrInternal, "db error")}, &mockPermRepo{}, nil)
	err := svc.DeleteRole(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCreatePolicy_Error(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{createErr: errors.New(errors.ErrInternal, "db error")})
	_, err := svc.CreatePolicy(context.Background(), &domain.Policy{Name: "test", TenantID: uuid.New()})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestDeletePolicy_Error(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{deleteErr: errors.New(errors.ErrInternal, "db error")})
	err := svc.DeletePolicy(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestGetPolicy_Error(t *testing.T) {
	svc := NewPolicyService(&mockPolicyRepo{getErr: errors.New(errors.ErrNotFound, "not found")})
	_, err := svc.GetPolicy(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestUpdateRole_Error(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{updateErr: errors.New(errors.ErrInternal, "db error")}, &mockPermRepo{}, nil)
	_, err := svc.UpdateRole(context.Background(), uuid.New(), nil, nil, nil)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestListRoles_WithResults(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{roles: map[uuid.UUID]*domain.Role{{}: {ID: uuid.New(), Name: "r"}}}, &mockPermRepo{}, nil)
	_, err := svc.ListRoles(context.Background(), uuid.New(), 1, 50)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestListPermissions_Success(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{perms: map[uuid.UUID]*domain.Permission{{}: {ID: uuid.New()}}}, nil)
	_, err := svc.ListPermissions(context.Background(), uuid.New(), 1, 50)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestListPermissions_PageSizeNormalization(t *testing.T) {
	svc := NewRoleService(&mockRoleRepo{}, &mockPermRepo{}, nil)
	// pageSize=0 triggers default 50 path
	_, err := svc.ListPermissions(context.Background(), uuid.New(), 1, 0)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	// pageSize=300 triggers default 50 path
	_, err = svc.ListPermissions(context.Background(), uuid.New(), 1, 300)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestGrantPermissionsToRole_Success(t *testing.T) {
	tenantID := uuid.New()
	roleID := uuid.New()
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
		roleID: {ID: roleID, TenantID: tenantID, Key: "test", Name: "Test"},
	}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: tenantID})
	granted, err := svc.GrantPermissionsToRole(ctx, roleID, []uuid.UUID{uuid.New()})
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if granted != 1 {
		t.Fatalf("expected 1 granted, got %d", granted)
	}
}

func TestRevokePermissionsFromRole_Success(t *testing.T) {
	tenantID := uuid.New()
	roleID := uuid.New()
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
		roleID: {ID: roleID, TenantID: tenantID, Key: "test", Name: "Test"},
	}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: tenantID})
	err := svc.RevokePermissionsFromRole(ctx, roleID, []uuid.UUID{uuid.New()})
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

// --- SetParent (Role Hierarchy) Tests ---

func TestSetParent_Success(t *testing.T) {
	tenantID := uuid.New()
	parent := &domain.Role{ID: uuid.New(), TenantID: tenantID, Key: "admin", Name: "Admin"}
	child := &domain.Role{ID: uuid.New(), TenantID: tenantID, Key: "editor", Name: "Editor"}
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
		parent.ID: parent,
		child.ID:  child,
	}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	updated, err := svc.SetParent(context.Background(), child.ID, parent.ID)
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if updated.ParentRoleID == nil || *updated.ParentRoleID != parent.ID {
		t.Fatalf("expected parent_id=%s, got %v", parent.ID, updated.ParentRoleID)
	}
}

func TestSetParent_SelfParent(t *testing.T) {
	roleID := uuid.New()
	role := &domain.Role{ID: roleID, TenantID: uuid.New(), Key: "r", Name: "R"}
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{roleID: role}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	_, err := svc.SetParent(context.Background(), roleID, roleID)
	if err == nil {
		t.Fatal("expected error for self-parent")
	}
	// Should be ErrInvalidArgument
	if !isErrorCode(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument, got: %v", err)
	}
}

func TestSetParent_DirectCycle(t *testing.T) {
	// A -> B (parent), then try B -> A (parent): should fail
	tenantID := uuid.New()
	aID := uuid.New()
	bID := uuid.New()
	a := &domain.Role{ID: aID, TenantID: tenantID, Key: "a", Name: "A", ParentRoleID: nil}
	b := &domain.Role{ID: bID, TenantID: tenantID, Key: "b", Name: "B", ParentRoleID: nil}
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{aID: a, bID: b}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	// Set A's parent to B
	_, err := svc.SetParent(context.Background(), aID, bID)
	if err != nil {
		t.Fatalf("first SetParent failed: %v", err)
	}

	// Now try B's parent to A — A already has B in chain, so B -> A creates cycle
	_, err = svc.SetParent(context.Background(), bID, aID)
	if err == nil {
		t.Fatal("expected cycle detection error")
	}
	if !isErrorCode(err, errors.ErrFailedPrecondition) {
		t.Fatalf("expected ErrFailedPrecondition, got: %v", err)
	}
}

func TestSetParent_TransitiveCycle(t *testing.T) {
	// Chain: C -> B -> A. Try A -> C: should fail
	tenantID := uuid.New()
	aID, bID, cID := uuid.New(), uuid.New(), uuid.New()
	a := &domain.Role{ID: aID, TenantID: tenantID, Key: "a", Name: "A", ParentRoleID: nil}
	b := &domain.Role{ID: bID, TenantID: tenantID, Key: "b", Name: "B", ParentRoleID: &aID}
	c := &domain.Role{ID: cID, TenantID: tenantID, Key: "c", Name: "C", ParentRoleID: &bID}
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{aID: a, bID: b, cID: c}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	// Try to set A's parent to C — would create A -> C -> B -> A cycle
	_, err := svc.SetParent(context.Background(), aID, cID)
	if err == nil {
		t.Fatal("expected transitive cycle detection error")
	}
	if !isErrorCode(err, errors.ErrFailedPrecondition) {
		t.Fatalf("expected ErrFailedPrecondition, got: %v", err)
	}
}

func TestSetParent_ParentNotFound(t *testing.T) {
	roleID := uuid.New()
	role := &domain.Role{ID: roleID, TenantID: uuid.New(), Key: "r", Name: "R"}
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{roleID: role}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	_, err := svc.SetParent(context.Background(), roleID, uuid.New())
	if err == nil {
		t.Fatal("expected error for non-existent parent")
	}
	if !isErrorCode(err, errors.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got: %v", err)
	}
}

func TestSetParent_RoleNotFound(t *testing.T) {
	parentID := uuid.New()
	parent := &domain.Role{ID: parentID, TenantID: uuid.New(), Key: "p", Name: "P"}
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{parentID: parent}}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	_, err := svc.SetParent(context.Background(), uuid.New(), parentID)
	if err == nil {
		t.Fatal("expected error for non-existent role")
	}
}

func TestSetParent_UpdateError(t *testing.T) {
	tenantID := uuid.New()
	parentID := uuid.New()
	childID := uuid.New()
	parent := &domain.Role{ID: parentID, TenantID: tenantID, Key: "p", Name: "P"}
	child := &domain.Role{ID: childID, TenantID: tenantID, Key: "c", Name: "C"}
	repo := &mockRoleRepo{
		roles:     map[uuid.UUID]*domain.Role{parentID: parent, childID: child},
		updateErr: errors.New(errors.ErrInternal, "db error"),
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	_, err := svc.SetParent(context.Background(), childID, parentID)
	if err == nil {
		t.Fatal("expected update error")
	}
	if !isErrorCode(err, errors.ErrInternal) {
		t.Fatalf("expected ErrInternal, got: %v", err)
	}
}

func TestSetParent_DeepChain_NoCycle(t *testing.T) {
	// Build a 10-level chain, verify no false-positive cycle detection
	tenantID := uuid.New()
	repo := &mockRoleRepo{roles: map[uuid.UUID]*domain.Role{}}
	var prevID *uuid.UUID
	var roleIDs []uuid.UUID
	for i := 0; i < 10; i++ {
		id := uuid.New()
		role := &domain.Role{ID: id, TenantID: tenantID, Key: "r" + string(rune('A'+i)), Name: "R" + string(rune('A'+i))}
		if prevID != nil {
			role.ParentRoleID = prevID
		}
		repo.roles[id] = role
		roleIDs = append(roleIDs, id)
		prevID = &id
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	// Set the last role's parent to the first role's parent (no cycle)
	_, err := svc.SetParent(context.Background(), roleIDs[9], roleIDs[0])
	if err != nil {
		t.Fatalf("expected success for deep chain, got: %v", err)
	}
}

func TestSetParent_GetByIDErrorOnRole(t *testing.T) {
	parentID := uuid.New()
	parent := &domain.Role{ID: parentID, TenantID: uuid.New(), Key: "p", Name: "P"}
	repo := &mockRoleRepo{
		roles:  map[uuid.UUID]*domain.Role{parentID: parent},
		getErr: errors.New(errors.ErrInternal, "db down"),
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	// GetByID will fail during cycle check (walking parent chain)
	_, err := svc.SetParent(context.Background(), uuid.New(), parentID)
	if err == nil {
		t.Fatal("expected error")
	}
}

// isErrorCode checks if an error has the given GGID error code.
func isErrorCode(err error, code errors.ErrorCode) bool {
	if err == nil {
		return false
	}
	ggidErr, ok := err.(*errors.GGIDError)
	if !ok {
		return false
	}
	return ggidErr.Code == code
}

// --- GetEffectivePermissions Tests ---

// mockRoleRepoWithPerms extends mockRoleRepo with actual permission storage.
type mockRoleRepoWithPerms struct {
	mockRoleRepo
	rolePerms map[uuid.UUID][]*domain.Permission
}

// (#191 R75) batched variant: default no-op for base mock; WithPerms adds data.
func (m *mockRoleRepo) GetRolePermissionsByRole(_ context.Context, roleIDs []uuid.UUID, _ uuid.UUID) (map[uuid.UUID][]*domain.Permission, error) {
	return map[uuid.UUID][]*domain.Permission{}, nil
}

func (m *mockRoleRepoWithPerms) GetRolePermissions(_ context.Context, roleIDs []uuid.UUID, _ uuid.UUID) ([]*domain.Permission, error) {
	if m.permErr != nil {
		return nil, m.permErr
	}
	seen := map[uuid.UUID]bool{}
	var result []*domain.Permission
	for _, rid := range roleIDs {
		for _, p := range m.rolePerms[rid] {
			if !seen[p.ID] {
				seen[p.ID] = true
				result = append(result, p)
			}
		}
	}
	return result, nil
}

func TestGetEffectivePermissions_NoChildren(t *testing.T) {
	tenantID := uuid.New()
	roleID := uuid.New()
	perm1 := &domain.Permission{ID: uuid.New(), Key: "read", Name: "Read", ResourceType: "docs", Action: "read"}
	repo := &mockRoleRepoWithPerms{
		mockRoleRepo: mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
			roleID: {ID: roleID, TenantID: tenantID, Key: "admin", Name: "Admin"},
		}},
		rolePerms: map[uuid.UUID][]*domain.Permission{roleID: {perm1}},
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	perms, err := svc.GetEffectivePermissions(context.Background(), roleID)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 1 {
		t.Fatalf("expected 1 perm, got %d", len(perms))
	}
	if perms[0].Key != "read" {
		t.Fatalf("expected read perm, got %s", perms[0].Key)
	}
}

func TestGetEffectivePermissions_WithChildren(t *testing.T) {
	tenantID := uuid.New()
	parentID := uuid.New()
	childID := uuid.New()
	grandchildID := uuid.New()

	// Hierarchy: parent → child → grandchild
	// parent has "admin.read", child has "docs.write", grandchild has "docs.read"
	parent := &domain.Role{ID: parentID, TenantID: tenantID, Key: "admin", Name: "Admin"}
	child := &domain.Role{ID: childID, TenantID: tenantID, Key: "editor", Name: "Editor", ParentRoleID: &parentID}
	grandchild := &domain.Role{ID: grandchildID, TenantID: tenantID, Key: "viewer", Name: "Viewer", ParentRoleID: &childID}

	perm1 := &domain.Permission{ID: uuid.New(), Key: "admin.read", Name: "Admin Read", ResourceType: "admin", Action: "read"}
	perm2 := &domain.Permission{ID: uuid.New(), Key: "docs.write", Name: "Docs Write", ResourceType: "docs", Action: "write"}
	perm3 := &domain.Permission{ID: uuid.New(), Key: "docs.read", Name: "Docs Read", ResourceType: "docs", Action: "read"}

	repo := &mockRoleRepoWithPerms{
		mockRoleRepo: mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
			parentID:     parent,
			childID:      child,
			grandchildID: grandchild,
		}},
		rolePerms: map[uuid.UUID][]*domain.Permission{
			parentID:     {perm1},
			childID:      {perm2},
			grandchildID: {perm3},
		},
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	// Parent should have 1 (its own only — no ancestors)
	perms, err := svc.GetEffectivePermissions(context.Background(), parentID)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 1 {
		t.Fatalf("expected 1 perm for parent (own only), got %d", len(perms))
	}

	// Child should have 2 (its own + inherited from parent)
	perms, err = svc.GetEffectivePermissions(context.Background(), childID)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 2 {
		t.Fatalf("expected 2 perms for child (own + parent), got %d", len(perms))
	}

	// Grandchild should have 3 (its own + child + parent via ancestor chain)
	perms, err = svc.GetEffectivePermissions(context.Background(), grandchildID)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 3 {
		t.Fatalf("expected 3 perms for grandchild (own + ancestors), got %d", len(perms))
	}
}

func TestGetEffectivePermissions_RoleNotFound(t *testing.T) {
	repo := &mockRoleRepoWithPerms{}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	_, err := svc.GetEffectivePermissions(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected error for non-existent role")
	}
}

func TestGetEffectivePermissions_ListError(t *testing.T) {
	tenantID := uuid.New()
	roleID := uuid.New()
	repo := &mockRoleRepoWithPerms{
		mockRoleRepo: mockRoleRepo{
			roles:   map[uuid.UUID]*domain.Role{roleID: {ID: roleID, TenantID: tenantID, Key: "r", Name: "R"}},
			listErr: errors.New(errors.ErrInternal, "db error"),
		},
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	_, err := svc.GetEffectivePermissions(context.Background(), roleID)
	if err == nil {
		t.Fatal("expected error from list failure")
	}
	if !isErrorCode(err, errors.ErrInternal) {
		t.Fatalf("expected ErrInternal, got: %v", err)
	}
}

func TestGetEffectivePermissions_DeduplicatesPerms(t *testing.T) {
	tenantID := uuid.New()
	parentID := uuid.New()
	childID := uuid.New()

	parent := &domain.Role{ID: parentID, TenantID: tenantID, Key: "admin", Name: "Admin"}
	child := &domain.Role{ID: childID, TenantID: tenantID, Key: "editor", Name: "Editor", ParentRoleID: &parentID}

	// Both parent and child have the same permission
	sharedPerm := &domain.Permission{ID: uuid.New(), Key: "shared", Name: "Shared", ResourceType: "docs", Action: "read"}

	repo := &mockRoleRepoWithPerms{
		mockRoleRepo: mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
			parentID: parent,
			childID:  child,
		}},
		rolePerms: map[uuid.UUID][]*domain.Permission{
			parentID: {sharedPerm},
			childID:  {sharedPerm}, // same permission
		},
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	// Should deduplicate: only 1 unique permission
	perms, err := svc.GetEffectivePermissions(context.Background(), parentID)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 1 {
		t.Fatalf("expected 1 deduplicated perm, got %d", len(perms))
	}
}

func TestGetEffectivePermissions_MultipleChildren(t *testing.T) {
	tenantID := uuid.New()
	parentID := uuid.New()
	child1ID := uuid.New()
	child2ID := uuid.New()

	parent := &domain.Role{ID: parentID, TenantID: tenantID, Key: "admin", Name: "Admin"}
	child1 := &domain.Role{ID: child1ID, TenantID: tenantID, Key: "editor", Name: "Editor", ParentRoleID: &parentID}
	child2 := &domain.Role{ID: child2ID, TenantID: tenantID, Key: "auditor", Name: "Auditor", ParentRoleID: &parentID}

	repo := &mockRoleRepoWithPerms{
		mockRoleRepo: mockRoleRepo{roles: map[uuid.UUID]*domain.Role{
			parentID: parent,
			child1ID: child1,
			child2ID: child2,
		}},
		rolePerms: map[uuid.UUID][]*domain.Permission{
			child1ID: {{ID: uuid.New(), Key: "docs.write", ResourceType: "docs", Action: "write"}},
			child2ID: {{ID: uuid.New(), Key: "audit.read", ResourceType: "audit", Action: "read"}},
		},
	}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	// Parent has no own perms and no ancestors = 0 perms
	perms, err := svc.GetEffectivePermissions(context.Background(), parentID)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 0 {
		t.Fatalf("expected 0 perms for parent (no own perms, no ancestors), got %d", len(perms))
	}

	// Child1 should have only its own perm (parent has none to inherit)
	perms, err = svc.GetEffectivePermissions(context.Background(), child1ID)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 1 {
		t.Fatalf("expected 1 perm for child1 (own only), got %d", len(perms))
	}
}

// countingBatchRepo counts batched roundtrips for the #191 regression: the
// aggregation handlers used to call GetRolePermissions 2x per role (~1001
// sequential queries for 500 roles); GetPermissionsForRoles must collapse
// that to one batched call per tenant.
type countingBatchRepo struct {
	mockRoleRepo
	batchCalls int
}

func (m *countingBatchRepo) GetRolePermissionsByRole(_ context.Context, roleIDs []uuid.UUID, _ uuid.UUID) (map[uuid.UUID][]*domain.Permission, error) {
	m.batchCalls++
	result := make(map[uuid.UUID][]*domain.Permission, len(roleIDs))
	for _, rid := range roleIDs {
		result[rid] = []*domain.Permission{{ID: uuid.New(), Key: "read"}}
	}
	return result, nil
}

func TestGetPermissionsForRoles_SingleRoundtripPerTenant(t *testing.T) {
	t1, t2 := uuid.New(), uuid.New()
	roles := make([]*domain.Role, 0, 10)
	for i := 0; i < 5; i++ {
		roles = append(roles, &domain.Role{ID: uuid.New(), TenantID: t1})
		roles = append(roles, &domain.Role{ID: uuid.New(), TenantID: t2})
	}
	repo := &countingBatchRepo{}
	svc := NewRoleService(repo, &mockPermRepo{}, nil)

	perms, err := svc.GetPermissionsForRoles(context.Background(), roles)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(perms) != 10 {
		t.Fatalf("expected 10 role buckets, got %d", len(perms))
	}
	if repo.batchCalls != 2 {
		t.Errorf("#191: expected exactly 2 batched roundtrips (one per tenant) for 10 roles in 2 tenants, got %d", repo.batchCalls)
	}

	// Empty input: zero roundtrips.
	repo.batchCalls = 0
	if _, err := svc.GetPermissionsForRoles(context.Background(), nil); err != nil {
		t.Fatalf("empty roles: %v", err)
	}
	if repo.batchCalls != 0 {
		t.Errorf("empty input must not hit the repo, got %d calls", repo.batchCalls)
	}
}
