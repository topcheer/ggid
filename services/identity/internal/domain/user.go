// Package domain defines the core domain entities for the Identity Service.
// These are pure Go types with no external dependencies (no ORM, no proto).
package domain

import (
	"net/netip"
	"time"

	"github.com/google/uuid"
)

// UserStatus represents the lifecycle state of a user account.
type UserStatus string

const (
	UserStatusActive   UserStatus = "active"
	UserStatusLocked   UserStatus = "locked"
	UserStatusDisabled UserStatus = "disabled"
	UserStatusDeleted  UserStatus = "deleted"
)

// IsValid returns true if the status is a recognised value.
func (s UserStatus) IsValid() bool {
	switch s {
	case UserStatusActive, UserStatusLocked, UserStatusDisabled, UserStatusDeleted:
		return true
	}
	return false
}

// CanAuthenticate returns true if a user in this status should be allowed to authenticate.
func (s UserStatus) CanAuthenticate() bool {
	return s == UserStatusActive
}

// User is the central identity entity.
type User struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	Username       string
	Email          string // denormalised primary email for quick lookups
	Phone          string
	Status         UserStatus
	EmailVerified  bool
	PhoneVerified  bool
	PrimaryEmailID *uuid.UUID
	DisplayName    string
	AvatarURL      string
	Locale         string
	Timezone       string
	ExternalID     string // SCIM externalId for enterprise directory sync
	LastLoginAt    *time.Time
	LastLoginIP    *netip.Addr
	PasswordHash   string // Argon2id encoded hash; empty for external-only users
	// IsAnonymous marks a user made by POST /api/v1/auth/anonymous for a device
	// that had nobody signed in (migration 086). Such a user has no address
	// (Email is "") and no password until a social sign-in adopts it.
	IsAnonymous bool
	// AnonymousDeviceID is the device an anonymous user was made for; kept after
	// adoption, empty for every other user.
	AnonymousDeviceID string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	DeletedAt         *time.Time // soft delete
}

// CreateUserInput holds the parameters for creating a new user.
type CreateUserInput struct {
	TenantID    uuid.UUID
	Username    string
	Email       string
	Phone       string
	Password    string // plaintext; will be hashed by the service layer
	DisplayName string
	Locale      string
	Timezone    string
	ExternalID  string // SCIM externalId
}

// UpdateUserInput holds optional fields for updating a user.
// Only non-nil fields will be applied.
type UpdateUserInput struct {
	Username    *string
	Email       *string
	Phone       *string
	DisplayName *string
	AvatarURL   *string
	Locale      *string
	Timezone    *string
}

// ListUsersFilter holds query parameters for listing users.
type ListUsersFilter struct {
	TenantID       uuid.UUID
	Search         string // matches username or email (ILIKE)
	UsernameExact  string // (#133) exact username match (unique index point query)
	EmailExact     string // (#133) exact email match (unique index point query)
	Status         *UserStatus
	CreatedAfter   *time.Time // filter: users created after this time
	CreatedBefore  *time.Time // filter: users created before this time
	LastLoginAfter *time.Time // filter: users who logged in after this time
	OrgID          *uuid.UUID // filter: users in this org
	RoleID         *uuid.UUID // filter: users with this role
	ExternalID     string     // SCIM: filter by externalId
	PageSize       int
	Offset         int
	SortBy         string // username, email, created_at, last_login_at
	SortDesc       bool
	// (#827 R40) keyset cursor: rows strictly after (CursorCreatedAt,
	// CursorID) in the (created_at ASC, id ASC) stable total order.
	// Honored only for the default created_at-ASC sort; other shapes
	// keep OFFSET paging.
	CursorCreatedAt *time.Time
	CursorID        uuid.UUID
}

// ListUsersResult holds paginated results.
type ListUsersResult struct {
	Users      []*User
	Total      int
	NextOffset int // 0 if no more pages
}
