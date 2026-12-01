package service

import (
	"context"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/authprovider"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
)

// (#MEDIUM-2) Self-registration creates the admin credential with
// enabled=false and only flips it on once the e-mail verification token is
// consumed. That gate is only worth anything if the PRODUCTION password
// login path (services/auth/cmd/main.go wires service.LocalProvider, not the
// pkg/authprovider one the unit env uses) actually rejects a disabled
// credential - including when the password itself is correct.
func TestLocalProvider_Login_RejectsDisabledCredential(t *testing.T) {
	tenantID := uuid.New()
	userID := uuid.New()
	repo := newTaCredRepo()

	hash := mustHashT(t, "CorrectHorse9!")
	disabled := &domain.Credential{
		ID:         uuid.New(),
		TenantID:   tenantID,
		UserID:     userID,
		Type:       domain.CredentialPassword,
		Identifier: "pending@example.com",
		Secret:     hash,
		Enabled:    false, // e-mail not verified yet
	}
	if err := repo.Create(context.Background(), disabled); err != nil {
		t.Fatalf("seed: %v", err)
	}

	p := NewLocalProvider(repo, conf.Default().Password)
	ctx := tenant.WithContext(context.Background(), &tenant.Context{
		TenantID: tenantID, IsolationLevel: tenant.IsolationShared,
	})

	_, err := p.Authenticate(ctx, authprovider.Credentials{
		Username: "pending@example.com", Password: "CorrectHorse9!",
	})
	if err == nil {
		t.Fatal("disabled credential with CORRECT password authenticated - " +
			"self-registered admin would be live before e-mail verification")
	}
	if !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("want disabled-credential rejection, got %v", err)
	}

	// The gate sits before the password check, so a disabled credential must
	// not accumulate failed attempts / get locked by probing.
	if disabled.FailedAttempts != 0 || disabled.LockedUntil != nil {
		t.Fatalf("disabled credential touched by lockout accounting: attempts=%d locked=%v",
			disabled.FailedAttempts, disabled.LockedUntil)
	}

	// Control: flipping Enabled on must make the same password succeed.
	disabled.Enabled = true
	res, err := p.Authenticate(ctx, authprovider.Credentials{
		Username: "pending@example.com", Password: "CorrectHorse9!",
	})
	if err != nil {
		t.Fatalf("enabled credential rejected: %v", err)
	}
	if res.LinkedUser == nil || *res.LinkedUser != userID {
		t.Fatalf("linked user mismatch: %+v", res)
	}

	// Control 2: wrong password on an ENABLED credential is still rejected.
	_, err = p.Authenticate(ctx, authprovider.Credentials{
		Username: "pending@example.com", Password: "wrong",
	})
	if err == nil {
		t.Fatal("wrong password accepted")
	}
}
