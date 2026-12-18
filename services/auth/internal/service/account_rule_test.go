package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// accountRuleClient answers every lookup with one fixed result.
type accountRuleClient struct {
	*NoopIdentityClient
	user *UserInfo
	err  error
}

func (c *accountRuleClient) GetUserByID(context.Context, uuid.UUID, uuid.UUID) (*UserInfo, error) {
	return c.user, c.err
}

// AccountMaySignIn is the rule behind every sign-in. Only an active account is
// admitted; an account whose status cannot be read is refused, never admitted.
func TestAccountMaySignInAdmitsOnlyAnActiveAccount(t *testing.T) {
	for _, c := range []struct {
		name     string
		user     *UserInfo
		err      error
		admitted bool
		want     string
	}{
		{name: "active", user: &UserInfo{Status: "active"}, admitted: true},
		{name: "deleted", user: &UserInfo{Status: "deleted"}, want: "account is deleted"},
		{name: "disabled", user: &UserInfo{Status: "disabled"}, want: "account is disabled"},
		{name: "locked", user: &UserInfo{Status: "locked"}, want: "account is locked"},
		{name: "the status cannot be read", err: errors.New("identity service unavailable"), want: "unable to verify account status"},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := &AuthService{identityClient: &accountRuleClient{user: c.user, err: c.err}}
			err := svc.AccountMaySignIn(context.Background(), uuid.New(), uuid.New())
			if c.admitted {
				if err != nil {
					t.Fatalf("an active account was refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("the account was admitted, want it refused with %q", c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("refused with %q, want it to say %q", err, c.want)
			}
		})
	}
}

// The password login applies the same rule: the passkey login was wired to it
// on that understanding, so the two must not drift apart.
func TestPasswordLoginIsRefusedByTheSameAccountRule(t *testing.T) {
	for _, status := range []string{"active", "deleted", "disabled", "locked"} {
		user := &UserInfo{ID: uuid.New(), Status: status}
		svc := &AuthService{identityClient: &accountRuleClient{user: user}}
		if err := svc.AccountMaySignIn(context.Background(), uuid.New(), user.ID); (err == nil) != (status == "active") {
			t.Errorf("status %s: AccountMaySignIn = %v", status, err)
		}
		if _, err := svc.signInableAccount(context.Background(), uuid.New(), user.ID); (err == nil) != (status == "active") {
			t.Errorf("status %s: the password login's rule = %v", status, err)
		}
	}
}
