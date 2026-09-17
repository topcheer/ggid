package handler

// (#83 R37) Regression: UpdateDepartment must send the FULL row to
// DeptService.Update. The old handler built a partial struct (empty Path,
// nil ParentID) and the repo writes every column unconditionally - every
// rename 500'd on the ''::ltree cast (or would clobber the hierarchy).

import (
	"context"
	"testing"

	orgpb "github.com/ggid/ggid/api/gen/org/v1"
	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/service"
	"github.com/google/uuid"
	"google.golang.org/grpc/metadata"
)

// fakeDeptRepo records the last struct Update received.
type fakeDeptRepo83 struct {
	stored  map[uuid.UUID]*domain.Department
	lastGot *domain.Department
}

func (f *fakeDeptRepo83) Create(_ context.Context, d *domain.Department, _ uuid.UUID) error {
	return nil
}
func (f *fakeDeptRepo83) GetByID(_ context.Context, id uuid.UUID, _ *uuid.UUID) (*domain.Department, error) {
	if d, ok := f.stored[id]; ok {
		cp := *d
		return &cp, nil
	}
	return nil, errNotFound83()
}
func (f *fakeDeptRepo83) ListByOrg(_ context.Context, _ uuid.UUID, _ *uuid.UUID) ([]*domain.Department, error) {
	return nil, nil
}
func (f *fakeDeptRepo83) ListByPathPrefix(_ context.Context, _ string, _ *uuid.UUID) ([]*domain.Department, error) {
	return nil, nil
}
func (f *fakeDeptRepo83) Update(_ context.Context, d *domain.Department, _ uuid.UUID) error {
	cp := *d
	f.lastGot = &cp
	if f.stored != nil {
		f.stored[d.ID] = &cp
	}
	return nil
}
func (f *fakeDeptRepo83) UpdatePathPrefix(_ context.Context, _, _ string) error    { return nil }
func (f *fakeDeptRepo83) Delete(_ context.Context, _ uuid.UUID, _ uuid.UUID) error { return nil }

type fakeOrgRepo83 struct {
	orgs map[uuid.UUID]*domain.Organization
}

func (f *fakeOrgRepo83) Create(_ context.Context, o *domain.Organization) error { return nil }
func (f *fakeOrgRepo83) GetByID(_ context.Context, id uuid.UUID, _ *uuid.UUID) (*domain.Organization, error) {
	if o, ok := f.orgs[id]; ok {
		return o, nil
	}
	return nil, errNotFound83()
}
func (f *fakeOrgRepo83) CountChildren(_ context.Context, _, _ uuid.UUID) (int, error) {
	return 0, nil
}

func (f *fakeOrgRepo83) ListByTenant(_ context.Context, _ uuid.UUID, _, _ int) ([]*domain.Organization, error) {
	return nil, nil
}
func (f *fakeOrgRepo83) GetSubTree(_ context.Context, _, _ uuid.UUID) ([]*domain.Organization, error) {
	return nil, nil
}
func (f *fakeOrgRepo83) Update(_ context.Context, o *domain.Organization) error   { return nil }
func (f *fakeOrgRepo83) Delete(_ context.Context, _ uuid.UUID, _ uuid.UUID) error { return nil }

type notFound83 struct{}

func (notFound83) Error() string { return "not found" }
func errNotFound83() error       { return notFound83{} }

func TestDeptHandler_UpdateDepartment_PreservesHierarchyFields(t *testing.T) {
	orgID := uuid.New()
	parent := uuid.New()
	deptID := uuid.New()
	tenantID := uuid.MustParse("99999999-9999-9999-9999-999999999999")

	deptRepo := &fakeDeptRepo83{stored: map[uuid.UUID]*domain.Department{
		deptID: {ID: deptID, OrgID: orgID, ParentID: &parent, Name: "Eng", Path: "root_eng", ManagerID: nil},
	}}
	orgRepo := &fakeOrgRepo83{orgs: map[uuid.UUID]*domain.Organization{
		orgID: {ID: orgID, TenantID: tenantID, Name: "acme"},
	}}

	h := NewDeptHandler(service.NewDeptService(deptRepo), service.NewOrgService(orgRepo))

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-tenant-id", tenantID.String()))
	newName := "Engineering"
	resp, err := h.UpdateDepartment(ctx, &orgpb.UpdateDeptRequest{
		Id:   deptID.String(),
		Name: &newName,
	})
	if err != nil {
		t.Fatalf("UpdateDepartment: %v", err)
	}

	got := deptRepo.lastGot
	if got == nil {
		t.Fatal("repo.Update was never called")
	}
	if got.Path != "root_eng" {
		t.Errorf("Path clobbered on rename: got %q want %q (#83)", got.Path, "root_eng")
	}
	if got.ParentID == nil || *got.ParentID != parent {
		t.Errorf("ParentID clobbered on rename: got %v want %v (#83)", got.ParentID, parent)
	}
	if got.Name != "Engineering" {
		t.Errorf("rename not applied: %q", got.Name)
	}
	if resp == nil || resp.Name != "Engineering" {
		t.Errorf("response missing updated name: %+v", resp)
	}
}
