package handler

// (#64 R31) Regression: only the invited user may accept an invitation;
// previously any same-tenant caller could activate arbitrary memberships.

import (
	"context"
	"testing"

	pb "github.com/ggid/ggid/api/gen/org/v1"
	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/repository"
	"github.com/ggid/ggid/services/org/internal/service"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type inviteMockRepo struct {
	members  map[uuid.UUID]*domain.Membership
	activate int
}

func (m *inviteMockRepo) CountByOrg(_ context.Context, _, _ uuid.UUID) (int, error) {
	return 0, nil
}

func (m *inviteMockRepo) Create(_ context.Context, mem *domain.Membership) error {
	m.members[mem.ID] = mem
	return nil
}
func (m *inviteMockRepo) Activate(_ context.Context, id uuid.UUID, _ uuid.UUID) error {
	m.activate++
	if mem, ok := m.members[id]; ok && mem.Status == domain.MembershipInvited {
		mem.Status = domain.MembershipActive
		return nil
	}
	return status.Error(codes.NotFound, "membership not found")
}
func (m *inviteMockRepo) Remove(_ context.Context, id uuid.UUID, _ uuid.UUID) error {
	if mem, ok := m.members[id]; ok {
		mem.Status = domain.MembershipRemoved
		return nil
	}
	return status.Error(codes.NotFound, "membership not found")
}

func (m *inviteMockRepo) RemoveByIDs(_ context.Context, ids []uuid.UUID, _ uuid.UUID) (int64, error) {
	var n int64
	for _, id := range ids {
		if mem, ok := m.members[id]; ok {
			mem.Status = domain.MembershipRemoved
			n++
		}
	}
	return n, nil
}

// (#835 R55) in-memory mirror of the tenant+org scoped ANY() subset match.
func (m *inviteMockRepo) MatchMemberUserIDs(_ context.Context, _, orgID uuid.UUID, userIDs []uuid.UUID) ([]uuid.UUID, error) {
	inOrg := map[uuid.UUID]bool{}
	for _, mem := range m.members {
		if mem.OrgID == orgID {
			inOrg[mem.UserID] = true
		}
	}
	matched := make([]uuid.UUID, 0, len(userIDs))
	seen := map[uuid.UUID]bool{}
	for _, uid := range userIDs {
		if inOrg[uid] && !seen[uid] {
			matched = append(matched, uid)
			seen[uid] = true
		}
	}
	return matched, nil
}

// (#835 R55) in-memory mirror of the org+user batch soft-remove.
func (m *inviteMockRepo) RemoveByOrgUserIDs(_ context.Context, _, orgID uuid.UUID, userIDs []uuid.UUID) (int64, error) {
	want := map[uuid.UUID]bool{}
	for _, uid := range userIDs {
		want[uid] = true
	}
	var n int64
	for _, mem := range m.members {
		if mem.OrgID == orgID && want[mem.UserID] {
			mem.Status = domain.MembershipRemoved
			n++
		}
	}
	return n, nil
}
func (m *inviteMockRepo) GetByID(_ context.Context, id uuid.UUID, _ *uuid.UUID) (*domain.Membership, error) {
	if mem, ok := m.members[id]; ok {
		return mem, nil
	}
	return nil, status.Error(codes.NotFound, "membership not found")
}
func (m *inviteMockRepo) List(_ context.Context, _ repository.ListMembersFilter, _, _ int) ([]*domain.Membership, error) {
	return nil, nil
}
func (m *inviteMockRepo) ExistsForScope(_ context.Context, _ *domain.Membership) (bool, error) {
	return false, nil
}

// (#790 R34) target-user validation gate (user assumed present in mocks).
func (m *inviteMockRepo) UserExistsForTenant(_ context.Context, _ uuid.UUID, _ uuid.UUID) (bool, error) {
	return true, nil
}

type inviteFixture struct {
	h        *MembershipHandler
	repo     *inviteMockRepo
	memID    uuid.UUID
	tenantID uuid.UUID
	invitee  uuid.UUID
}

func newInviteFixture(t *testing.T) *inviteFixture {
	t.Helper()
	f := &inviteFixture{
		tenantID: uuid.New(),
		invitee:  uuid.New(),
	}
	f.memID = uuid.New()
	f.repo = &inviteMockRepo{members: map[uuid.UUID]*domain.Membership{
		f.memID: {ID: f.memID, TenantID: f.tenantID, UserID: f.invitee, Status: domain.MembershipInvited},
	}}
	f.h = NewMembershipHandler(service.NewMembershipService(f.repo), nil)
	return f
}

func callerCtx(tenantID, userID string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"x-tenant-id", tenantID,
		"x-user-id", userID,
	))
}

func TestAcceptInvitation_ByInviteeSucceeds(t *testing.T) {
	f := newInviteFixture(t)
	resp, err := f.h.AcceptInvitation(callerCtx(f.tenantID.String(), f.invitee.String()),
		&pb.AcceptInvitationRequest{MembershipId: f.memID.String()})
	if err != nil {
		t.Fatalf("invitee accept failed: %v", err)
	}
	if resp == nil || f.repo.activate != 1 {
		t.Fatalf("expected exactly one activation, got %d", f.repo.activate)
	}
	if f.repo.members[f.memID].Status != domain.MembershipActive {
		t.Fatal("membership should be active")
	}
}

func TestAcceptInvitation_ByOtherUserForbidden(t *testing.T) {
	f := newInviteFixture(t)
	other := uuid.New()
	_, err := f.h.AcceptInvitation(callerCtx(f.tenantID.String(), other.String()),
		&pb.AcceptInvitationRequest{MembershipId: f.memID.String()})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for non-invitee, got %v", err)
	}
}

func TestAcceptInvitation_NoUserIdFailClosed(t *testing.T) {
	f := newInviteFixture(t)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-tenant-id", f.tenantID.String()))
	_, err := f.h.AcceptInvitation(ctx, &pb.AcceptInvitationRequest{MembershipId: f.memID.String()})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied without x-user-id, got %v", err)
	}
}
