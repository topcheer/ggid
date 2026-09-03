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
	created   []*domain.User
	addedMail string
}

func (f *r250FakeRepo) Pool() *pgxpool.Pool { return nil }
func (f *r250FakeRepo) GetUserByUsername(ctx context.Context, t uuid.UUID, u string) (*domain.User, error) {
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
