// Package service implements the Org Service business logic.
package service

import (
	"context"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/org/internal/domain"
	"github.com/ggid/ggid/services/org/internal/repository"
	"github.com/google/uuid"
)

// --- Interfaces for testability ---

// TenantRepo provides tenant persistence operations.
type TenantRepo interface {
	Create(ctx context.Context, t *domain.Tenant) error
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Tenant, error)
	GetBySlug(ctx context.Context, slug string) (*domain.Tenant, error)
	Update(ctx context.Context, t *domain.Tenant) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// OrgRepo provides organization tree persistence.
type OrgRepo interface {
	Create(ctx context.Context, org *domain.Organization) error
	GetByID(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Organization, error)
	ListByTenant(ctx context.Context, tenantID uuid.UUID, limit, offset int) ([]*domain.Organization, error)
	// CountChildren (#816 R44): stats used to page the WHOLE tenant org
	// table into memory and count children in Go - one COUNT instead.
	CountChildren(ctx context.Context, tenantID, parentID uuid.UUID) (int, error)
	GetSubTree(ctx context.Context, tenantID, rootID uuid.UUID) ([]*domain.Organization, error)
	Update(ctx context.Context, org *domain.Organization) error
	Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error
}

// DeptRepo provides department persistence.
type DeptRepo interface {
	// (#573 E1 E6 R328 batch-3) caller tenant threaded through: reads
	// dual-mode (*uuid, nil = pre-guard validation load), writes strict.
	Create(ctx context.Context, dept *domain.Department, tenantID uuid.UUID) error
	GetByID(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Department, error)
	ListByOrg(ctx context.Context, orgID uuid.UUID, tenantID *uuid.UUID) ([]*domain.Department, error)
	ListByPathPrefix(ctx context.Context, prefix string, tenantID *uuid.UUID) ([]*domain.Department, error)
	Update(ctx context.Context, dept *domain.Department, tenantID uuid.UUID) error
	// UpdatePathPrefix atomically rewrites a path prefix across a subtree
	// (#83 R37) - single SQL statement, no snapshot-then-loop tearing.
	UpdatePathPrefix(ctx context.Context, oldPrefix, newPrefix string) error
	Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error
}

// TeamRepo provides team persistence.
type TeamRepo interface {
	// (#573 E1 E6 R328 batch-3) caller tenant threaded through (dual-mode
	// reads / strict writes, same convention as DeptRepo).
	Create(ctx context.Context, team *domain.Team, tenantID uuid.UUID) error
	GetByID(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Team, error)
	ListByOrg(ctx context.Context, orgID uuid.UUID, limit, offset int, tenantID *uuid.UUID) ([]*domain.Team, int, error)
	Update(ctx context.Context, team *domain.Team, tenantID uuid.UUID) error
	Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error
}

// MemberRepo provides membership persistence.
type MemberRepo interface {
	Create(ctx context.Context, m *domain.Membership) error
	Activate(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error
	Remove(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error
	RemoveByIDs(ctx context.Context, ids []uuid.UUID, tenantID uuid.UUID) (int64, error)
	GetByID(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Membership, error)
	List(ctx context.Context, filter repository.ListMembersFilter, limit, offset int) ([]*domain.Membership, error)
	// CountByOrg (#816 R44): same page-loop-to-COUNT conversion for stats.
	CountByOrg(ctx context.Context, tenantID, orgID uuid.UUID) (int, error)
	// ExistsForScope (#64 R31) invite dedup check.
	ExistsForScope(ctx context.Context, m *domain.Membership) (bool, error)
	// UserExistsForTenant (#790 R34) blocks cross-tenant ghost members.
	UserExistsForTenant(ctx context.Context, userID, tenantID uuid.UUID) (bool, error)
	// MatchMemberUserIDs (#835 R55) tenant+org scoped subset match in one
	// round-trip - replaces the bulk-remove List-page matching.
	MatchMemberUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) ([]uuid.UUID, error)
	// RemoveByOrgUserIDs (#835 R55) single-round-trip batch soft-remove by
	// (tenant, org, user_id).
	RemoveByOrgUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) (int64, error)
}

// --- TenantService ---

type TenantService struct {
	repo TenantRepo
}

func NewTenantService(repo TenantRepo) *TenantService {
	return &TenantService{repo: repo}
}

func (s *TenantService) Create(ctx context.Context, t *domain.Tenant) (*domain.Tenant, error) {
	if t.Slug == "" {
		return nil, errors.InvalidArgument("slug is required")
	}
	if t.Plan == "" {
		t.Plan = domain.PlanFree
	}
	if t.Status == "" {
		t.Status = domain.TenantActive
	}
	if t.MaxUsers == 0 {
		t.MaxUsers = 50
	}
	if err := s.repo.Create(ctx, t); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "create tenant", err)
	}
	return t, nil
}

func (s *TenantService) Get(ctx context.Context, id uuid.UUID) (*domain.Tenant, error) {
	return s.repo.GetByID(ctx, id)
}

func (s *TenantService) GetBySlug(ctx context.Context, slug string) (*domain.Tenant, error) {
	return s.repo.GetBySlug(ctx, slug)
}

func (s *TenantService) Update(ctx context.Context, t *domain.Tenant) (*domain.Tenant, error) {
	if err := s.repo.Update(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

func (s *TenantService) Delete(ctx context.Context, id uuid.UUID) error {
	return s.repo.Delete(ctx, id)
}

// Suspend marks a tenant as suspended, blocking logins and API access.
func (s *TenantService) Suspend(ctx context.Context, id uuid.UUID) error {
	t, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if t.Status == domain.TenantSuspended {
		return errors.InvalidArgument("tenant is already suspended")
	}
	t.Status = domain.TenantSuspended
	return s.repo.Update(ctx, t)
}

// Activate restores a previously suspended tenant to active status.
func (s *TenantService) Activate(ctx context.Context, id uuid.UUID) error {
	t, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if t.Status != domain.TenantSuspended {
		return errors.InvalidArgument("tenant is not suspended")
	}
	t.Status = domain.TenantActive
	return s.repo.Update(ctx, t)
}

// --- OrgService ---

type OrgService struct {
	repo OrgRepo
}

func NewOrgService(repo OrgRepo) *OrgService {
	return &OrgService{repo: repo}
}

func (s *OrgService) Create(ctx context.Context, org *domain.Organization) (*domain.Organization, error) {
	if org.Name == "" {
		return nil, errors.InvalidArgument("organization name is required")
	}
	if err := s.repo.Create(ctx, org); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "create organization", err)
	}
	return org, nil
}

func (s *OrgService) Get(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Organization, error) {
	return s.repo.GetByID(ctx, id, tenantID)
}

// CountChildren (#816 R44) passthrough for stats.
func (s *OrgService) CountChildren(ctx context.Context, tenantID, parentID uuid.UUID) (int, error) {
	return s.repo.CountChildren(ctx, tenantID, parentID)
}

func (s *OrgService) List(ctx context.Context, tenantID uuid.UUID, page, pageSize int) ([]*domain.Organization, error) {
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset > 100000 {
		// (#583 R28 sa-54) identity-family precedent (user_search_handler
		// / clampListBounds, #513 R298): unbounded or overflow-wrapped
		// offsets are clamped, never passed raw into SQL OFFSET.
		offset = 100000
	}
	return s.repo.ListByTenant(ctx, tenantID, pageSize, offset)
}

func (s *OrgService) GetSubTree(ctx context.Context, tenantID, rootID uuid.UUID) ([]*domain.Organization, error) {
	return s.repo.GetSubTree(ctx, tenantID, rootID)
}

// ListAllForTree (#572-family R36) returns every org of the tenant in ONE
// round trip, bounded at 2000 - the tree endpoint used to loop List() at the
// valid page cap (up to 10 serial OFFSET round trips per request, O(n^2)
// scan cost as pages grow). Bypasses the paged List() clamp on purpose:
// this is the internal full-tree loader, not a user-facing list API.
//
// (#1005 R79) the bound used to truncate silently: a tenant with more than
// 2000 orgs got a tree that was missing whole subtrees with no signal. The
// probe now fetches LIMIT maxTreeOrgs+1 and reports truncated=true when the
// 2001st row exists, so the handler can surface it instead of hiding it.
const maxTreeOrgs = 2000

func (s *OrgService) ListAllForTree(ctx context.Context, tenantID uuid.UUID) ([]*domain.Organization, bool, error) {
	orgs, err := s.repo.ListByTenant(ctx, tenantID, maxTreeOrgs+1, 0)
	if err != nil {
		return nil, false, err
	}
	if len(orgs) > maxTreeOrgs {
		return orgs[:maxTreeOrgs], true, nil
	}
	return orgs, false, nil
}

func (s *OrgService) Update(ctx context.Context, org *domain.Organization) (*domain.Organization, error) {
	if err := s.repo.Update(ctx, org); err != nil {
		return nil, err
	}
	return org, nil
}

func (s *OrgService) Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	return s.repo.Delete(ctx, id, tenantID)
}

// --- DeptService ---

type DeptService struct {
	repo DeptRepo
}

func NewDeptService(repo DeptRepo) *DeptService {
	return &DeptService{repo: repo}
}

func (s *DeptService) Create(ctx context.Context, dept *domain.Department, tenantID uuid.UUID) (*domain.Department, error) {
	if dept.Name == "" {
		return nil, errors.InvalidArgument("department name is required")
	}
	if err := s.repo.Create(ctx, dept, tenantID); err != nil {
		// (#906 R39) the repo maps a missing parent to NotFound via mapErr -
		// preserve the 404 semantics instead of flattening it into a 500
		// (#849 Invite-family fix; the dept arm was missed).
		if ne, ok := err.(*errors.GGIDError); ok && ne.Code == errors.ErrNotFound {
			return nil, ne
		}
		return nil, errors.Wrap(errors.ErrInternal, "create department", err)
	}
	return dept, nil
}

func (s *DeptService) Get(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Department, error) {
	return s.repo.GetByID(ctx, id, tenantID)
}

func (s *DeptService) ListByOrg(ctx context.Context, orgID uuid.UUID, tenantID *uuid.UUID) ([]*domain.Department, error) {
	return s.repo.ListByOrg(ctx, orgID, tenantID)
}

func (s *DeptService) Update(ctx context.Context, dept *domain.Department, tenantID uuid.UUID) (*domain.Department, error) {
	if err := s.repo.Update(ctx, dept, tenantID); err != nil {
		return nil, err
	}
	return dept, nil
}

// UpdateChildPaths cascades path prefix changes to all descendant departments.
// (#83 R37) Single atomic statement instead of snapshot-then-loop: the old
// per-row UPDATEs were individual autocommits - a crash mid-loop or a
// concurrent grandchild move left torn path trees. (The moved row itself is
// already rewritten by Update before this runs, so <@ oldPrefix only hits
// descendants.) Crash-between-Update-and-cascade remains possible until the
// move is wrapped in one transaction - tracked in #83.
func (s *DeptService) UpdateChildPaths(ctx context.Context, oldPrefix, newPrefix string) error {
	return s.repo.UpdatePathPrefix(ctx, oldPrefix, newPrefix)
}

func (s *DeptService) Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	return s.repo.Delete(ctx, id, tenantID)
}

// --- TeamService ---

type TeamService struct {
	repo TeamRepo
}

func NewTeamService(repo TeamRepo) *TeamService {
	return &TeamService{repo: repo}
}

func (s *TeamService) Create(ctx context.Context, team *domain.Team, tenantID uuid.UUID) (*domain.Team, error) {
	if team.Name == "" {
		return nil, errors.InvalidArgument("team name is required")
	}
	if err := s.repo.Create(ctx, team, tenantID); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "create team", err)
	}
	return team, nil
}

func (s *TeamService) Get(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Team, error) {
	return s.repo.GetByID(ctx, id, tenantID)
}

func (s *TeamService) List(ctx context.Context, orgID uuid.UUID, page, pageSize int, tenantID *uuid.UUID) ([]*domain.Team, int, error) {
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset > 100000 {
		// (#583 R28 sa-54) identity-family precedent (user_search_handler
		// / clampListBounds, #513 R298): unbounded or overflow-wrapped
		// offsets are clamped, never passed raw into SQL OFFSET.
		offset = 100000
	}
	return s.repo.ListByOrg(ctx, orgID, pageSize, offset, tenantID)
}

func (s *TeamService) Update(ctx context.Context, team *domain.Team, tenantID uuid.UUID) (*domain.Team, error) {
	if err := s.repo.Update(ctx, team, tenantID); err != nil {
		return nil, err
	}
	return team, nil
}

func (s *TeamService) Delete(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	return s.repo.Delete(ctx, id, tenantID)
}

// --- MembershipService ---

type MembershipService struct {
	repo MemberRepo
}

func NewMembershipService(repo MemberRepo) *MembershipService {
	return &MembershipService{repo: repo}
}

func (s *MembershipService) Invite(ctx context.Context, m *domain.Membership) (*domain.Membership, error) {
	if m.Status == "" {
		m.Status = domain.MembershipInvited
	}
	// (#790 R34) target-user validation: all four invite paths (single add,
	// bulk, CSV, gRPC) hand us a client-supplied user UUID, and
	// memberships.user_id has no FK - without this check an org-admin could
	// bind another tenant's user as a permanent ghost member (list echo,
	// license counts). Single gateway for all paths; bulk/CSV map the
	// rejection to a per-row error item.
	if ok, err := s.repo.UserExistsForTenant(ctx, m.UserID, m.TenantID); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "invite member: user lookup", err)
	} else if !ok {
		return nil, errors.NotFound("user in tenant", m.UserID.String())
	}
	// (#64 R31) duplicate invites created parallel membership rows that
	// could both activate. (#849 R57) the advisory pre-check below is now
	// backed by uq_memberships_live_scope (deploy 073 / org 000003) with
	// ON CONFLICT DO NOTHING in the repo, so concurrent invites cannot both
	// land regardless of this check.
	if exists, err := s.repo.ExistsForScope(ctx, m); err != nil {
		return nil, errors.Wrap(errors.ErrInternal, "invite member", err)
	} else if exists {
		return nil, errors.AlreadyExists("membership", m.UserID.String())
	}
	if err := s.repo.Create(ctx, m); err != nil {
		// (#849 R57) the repo maps the unique-index conflict to
		// AlreadyExists - preserve the 409 semantics instead of wrapping
		// the race loser into a 500.
		if ae, ok := err.(*errors.GGIDError); ok && ae.Code == errors.ErrAlreadyExists {
			return nil, ae
		}
		return nil, errors.Wrap(errors.ErrInternal, "invite member", err)
	}
	return m, nil
}

// Get retrieves a membership by ID (for tenant validation).
func (s *MembershipService) Get(ctx context.Context, id uuid.UUID, tenantID *uuid.UUID) (*domain.Membership, error) {
	return s.repo.GetByID(ctx, id, tenantID)
}

// (#573 E1 R328 batch-2) tenant bound through to Activate (row tenant,
// verified by the caller's validateObjectTenant guard).
func (s *MembershipService) AcceptInvitation(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	return s.repo.Activate(ctx, id, tenantID)
}

func (s *MembershipService) Remove(ctx context.Context, id uuid.UUID, tenantID uuid.UUID) error {
	return s.repo.Remove(ctx, id, tenantID)
}

func (s *MembershipService) RemoveByIDs(ctx context.Context, ids []uuid.UUID, tenantID uuid.UUID) (int64, error) {
	return s.repo.RemoveByIDs(ctx, ids, tenantID)
}

// MatchMemberUserIDs (#835 R55) passthrough for the bulk-remove contract.
func (s *MembershipService) MatchMemberUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) ([]uuid.UUID, error) {
	return s.repo.MatchMemberUserIDs(ctx, tenantID, orgID, userIDs)
}

// RemoveByOrgUserIDs (#835 R55) passthrough for the bulk-remove contract.
func (s *MembershipService) RemoveByOrgUserIDs(ctx context.Context, tenantID, orgID uuid.UUID, userIDs []uuid.UUID) (int64, error) {
	return s.repo.RemoveByOrgUserIDs(ctx, tenantID, orgID, userIDs)
}

// CountByOrg (#816 R44) passthrough for stats.
func (s *MembershipService) CountByOrg(ctx context.Context, tenantID, orgID uuid.UUID) (int, error) {
	return s.repo.CountByOrg(ctx, tenantID, orgID)
}

func (s *MembershipService) List(ctx context.Context, filter repository.ListMembersFilter, page, pageSize int) ([]*domain.Membership, error) {
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset > 100000 {
		// (#583 R28 sa-54) identity-family precedent (user_search_handler
		// / clampListBounds, #513 R298): unbounded or overflow-wrapped
		// offsets are clamped, never passed raw into SQL OFFSET.
		offset = 100000
	}
	return s.repo.List(ctx, filter, pageSize, offset)
}
