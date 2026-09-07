package service

// (#250 R100) regression: CreateUser must normalize the email at the write
// boundary (ToLower+TrimSpace). Emails were stored verbatim while every
// lookup and the DB unique constraint are case-sensitive - User@x.com and
// user@x.com became two accounts and split identity across them.

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/google/uuid"
)

type r250FakeRepo struct {
	repository.UserRepository
	created        []*domain.User
	addedMail      string
	probedUsername string // (R201) dup-check probe capture
}

func (f *r250FakeRepo) Pool() *pgxpool.Pool { return nil }
func (f *r250FakeRepo) ListUserEmails(ctx context.Context, t, uid uuid.UUID) ([]*domain.UserEmail, error) {
	return nil, nil
}
func (f *r250FakeRepo) GetUserByUsername(ctx context.Context, t uuid.UUID, u string) (*domain.User, error) {
	f.probedUsername = u // (R201) capture the probe form
	return nil, nil
}
func (f *r250FakeRepo) GetUserByEmail(ctx context.Context, t uuid.UUID, e string) (*domain.User, error) {
	return nil, nil
}
func (f *r250FakeRepo) CreateUser(ctx context.Context, u *domain.User) error {
	f.created = append(f.created, u)
	return nil
}
func (f *r250FakeRepo) AddUserEmail(ctx context.Context, t, uid uuid.UUID, e string) (*domain.UserEmail, error) {
	f.addedMail = e
	return &domain.UserEmail{ID: uuid.New()}, nil
}
func (f *r250FakeRepo) SetPrimaryEmail(ctx context.Context, t, uid, eid uuid.UUID) (*domain.UserEmail, error) {
	return &domain.UserEmail{}, nil
}

func TestCreateUser_NormalizesEmail(t *testing.T) {
	repo := &r250FakeRepo{}
	svc := NewIdentityService(repo)
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.New()})

	user, err := svc.CreateUser(ctx, &domain.CreateUserInput{
		Username: "alice", Email: "  Alice@Corp.COM  ", Password: "Passw0rd!Passw0rd!",
		DisplayName: "Alice",
	})
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if user.Email != "alice@corp.com" {
		t.Fatalf("#250 email must be lowercased+trimmed, got %q", user.Email)
	}
	if repo.addedMail != "alice@corp.com" {
		t.Fatalf("#250 the primary email record must carry the normalized form, got %q", repo.addedMail)
	}
}

// (#255 R103) regression: usernames that collide with the email/phone
// namespaces must be rejected at the CreateUser boundary (the admin/SCIM/
// JIT/bulk funnel previously had length-only checks).
func TestCreateUser_RejectsAmbiguousUsername(t *testing.T) {
	repo := &r250FakeRepo{}
	svc := NewIdentityService(repo)
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.New()})
	for _, bad := range []string{"bob@evil.com", "+15551234567", "bob smith", "bob\tx"} {
		if _, err := svc.CreateUser(ctx, &domain.CreateUserInput{
			Username: bad, Email: "ok@x.com", Password: "Passw0rd!Passw0rd!",
		}); err == nil {
			t.Fatalf("username %q must be rejected", bad)
		}
	}
}

// (#256 R103) regression: AddUserEmail applies the same normalization funnel
// as CreateUser - raw strings were copied verbatim into user_emails and then
// back into users.email by SetPrimaryEmail/the sync trigger, re-opening the
// #250 case-twin hole.
func TestAddUserEmail_Normalizes(t *testing.T) {
	repo := &r250FakeRepo{}
	svc := NewIdentityService(repo)
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.New()})
	// r250FakeRepo.AddUserEmail records the string it receives.
	if _, err := svc.AddUserEmail(ctx, uuid.New(), "  Alice@Corp.COM  "); err != nil {
		t.Fatalf("add failed: %v", err)
	}
	if repo.addedMail != "alice@corp.com" {
		t.Fatalf("#256 AddUserEmail must normalize, got %q", repo.addedMail)
	}
	if _, err := svc.AddUserEmail(ctx, uuid.New(), "no-at-sign"); err == nil {
		t.Fatal("#256 AddUserEmail must reject a string without @")
	}
}

// (#258 R104) regression: LDAP-provisioned usernames go through the same
// charset rule as every other creation path (raw sAMAccountName previously
// re-opened the #255 ambiguous namespace).
func TestSanitizeLDAPUsername(t *testing.T) {
	cases := map[string]string{
		"bob.smith":    "bob.smith",   // already safe
		"Bob.Smith":    "bob.smith",   // lowercased
		"bob@evil.com": "bobevil.com", // @ stripped (removed)
		"  alice  ":    "alice",       // trimmed
		"+15551234567": "15551234567", // '+' stripped
		"bob smith":    "bobsmith",    // space stripped
		"%%":           "",            // nothing survives
	}
	for raw, want := range cases {
		if got := sanitizeLDAPUsername(raw); got != want {
			t.Errorf("sanitizeLDAPUsername(%q) = %q, want %q", raw, got, want)
		}
	}
}
