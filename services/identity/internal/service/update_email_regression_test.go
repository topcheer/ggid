package service

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/identity/internal/domain"
)

// (#375 R180) the update path used to pass Email through with a length
// check only; SCIM PUT/bulk PATCH ship raw emails[0].Value and the
// users(tenant_id,email) UNIQUE is case-sensitive, so a mixed-case twin
// reopened the #250 case-twin split. Pins: normalization + twin dedup.
func TestUpdateUser_EmailNormalizedAndDeduped(t *testing.T) {
	repo := newMockRepo()
	svc := NewIdentityService(repo)

	a := uuid.New()
	b := uuid.New()
	repo.users[a] = &domain.User{ID: a, Username: "a", Email: "user@x.com", TenantID: testTenantID}
	repo.users[b] = &domain.User{ID: b, Username: "b", Email: "other@x.com", TenantID: testTenantID}

	// 1. normalization: mixed-case + surrounding spaces are folded before the write.
	raw := "  Updated@X.com "
	input := &domain.UpdateUserInput{Email: &raw}
	u, err := svc.UpdateUser(testCtx(testTenantID), b, input)
	if err != nil {
		t.Fatalf("update with normalized email failed: %v", err)
	}
	if u.Email != "updated@x.com" {
		t.Fatalf("expected normalized 'updated@x.com', got %q", u.Email)
	}

	// 2. case-twin dedup: B re-targeting A's stored email (case-shifted) is rejected.
	twin := "USER@X.com"
	input = &domain.UpdateUserInput{Email: &twin}
	if _, err := svc.UpdateUser(testCtx(testTenantID), b, input); err == nil {
		t.Fatal("case-twin email update must be rejected as AlreadyExists")
	}

	// 3. self-identity: updating to your own (normalized) email is fine.
	own := "Updated@X.com"
	input = &domain.UpdateUserInput{Email: &own}
	if _, err := svc.UpdateUser(testCtx(testTenantID), b, input); err != nil {
		t.Fatalf("self email update should pass, got %v", err)
	}
	_ = context.Background()
}
