package service

// (R200 sa-176) regression: CreateUser must normalize the username at the
// same write boundary as the email. login_orchestrator lowercases the
// identifier before the exact-match lookup, so a mixed-case "Alice" created
// via admin/SCIM/JIT could never log in by username, and the case-sensitive
// dup-check let Alice/alice coexist as twin accounts (the #250 email-twin
// shape; #258 fixed only the LDAP path).

import (
	"context"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/google/uuid"
)

func TestCreateUser_NormalizesUsername(t *testing.T) {
	repo := &r250FakeRepo{} // same harness: captures created users
	svc := NewIdentityService(repo)
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.New()})

	user, err := svc.CreateUser(ctx, &domain.CreateUserInput{
		Username: "Alice.Cooper", Email: "alice@corp.com", Password: "Passw0rd!Passw0rd!",
		DisplayName: "Alice",
	})
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if user.Username != "alice.cooper" {
		t.Fatalf("username must be lowercased at the write boundary, got %q", user.Username)
	}
	// The dup-check must have probed the LOWERCASED form (the value the
	// login path will look up), not the raw input.
	if repo.probedUsername != "alice.cooper" {
		t.Fatalf("dup-check must probe the normalized username, got %q", repo.probedUsername)
	}
}
