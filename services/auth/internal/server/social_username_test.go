package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// ruleBoundIdentity answers CreateUserFromSocial the way the identity service
// does. The in-memory one accepts any name, which hid that social accounts
// were asked for under their own address: the identity service refuses a
// name with '@' in it (identity_service.go, validateUsername) and answers 409
// for a name or an address an account of the tenant already has.
type ruleBoundIdentity struct {
	*service.NoopIdentityClient
	byName    map[string]bool
	byAddress map[string]bool
	verified  map[uuid.UUID]bool
	attempts  []string
}

func newRuleBoundIdentity() *ruleBoundIdentity {
	return &ruleBoundIdentity{
		NoopIdentityClient: service.NewNoopIdentityClient(),
		byName:             map[string]bool{},
		byAddress:          map[string]bool{},
		verified:           map[uuid.UUID]bool{},
	}
}

// MarkEmailVerified answers like the identity service's endpoint: the
// address must be one of the account's.
func (r *ruleBoundIdentity) MarkEmailVerified(ctx context.Context, tenantID, userID uuid.UUID, email string) error {
	user, err := r.NoopIdentityClient.GetUserByID(ctx, tenantID, userID)
	if err != nil || user == nil || !strings.EqualFold(user.Email, email) {
		return fmt.Errorf("identity service returned 400")
	}
	r.verified[userID] = true
	return r.NoopIdentityClient.MarkEmailVerified(ctx, tenantID, userID, email)
}

func (r *ruleBoundIdentity) CreateUserFromSocial(_ context.Context, tenantID uuid.UUID, username, email, displayName, _ string, _ string, _ map[string]any) (*service.UserInfo, error) {
	r.attempts = append(r.attempts, username)
	if strings.ContainsAny(username, "@ \t\n\r") || strings.HasPrefix(username, "+") ||
		len(username) < 3 || len(username) > 64 {
		return nil, fmt.Errorf("identity service returned 400")
	}
	if r.byName[username] || r.byAddress[strings.ToLower(email)] {
		return nil, service.ErrIdentityConflict
	}
	r.byName[username] = true
	r.byAddress[strings.ToLower(email)] = true
	u := &service.UserInfo{
		ID: uuid.New(), TenantID: tenantID, Username: username, Email: email,
		DisplayName: displayName, Status: "active",
	}
	r.AddUser(u)
	return u, nil
}

func newSocialCreatorHarness(t *testing.T, idc *ruleBoundIdentity) *Handler {
	t.Helper()
	h := &Handler{authSvc: service.NewAuthService(conf.Default(), nil, nil, nil, nil, nil, service.NewRateLimiter(nil), idc, nil)}
	if h.authSvc.IdentityClient() == nil {
		t.Fatal("the identity client was not wired")
	}
	return h
}

var annTheAppleUser = &social.UserInfo{
	Provider: "apple", ExternalID: "000001.6f3c9a71e2d54b8f9c0a1b2c3d4e5f6a.0711",
	Email: "ann@privaterelay.appleid.com", Name: "Ann Example", EmailVerified: true,
}

// An account for a provider identity used to be requested under the identity's
// own address. The identity service refuses that name, so no social account
// could be created at all - by the linking page's "create" or without a prompt.
func TestCreateSocialUser_UnderANameTheIdentityServiceAccepts(t *testing.T) {
	for _, c := range []struct {
		name     string
		info     *social.UserInfo
		want     string
		verified bool
	}{
		{"address with a relay domain", annTheAppleUser, "ann", true},
		{"address whose local part has other characters", &social.UserInfo{
			Provider: "google", ExternalID: "g-1", Email: "First.Last+news@Example.com", Name: "First Last",
		}, "First.Last-news", false},
		{"no address", &social.UserInfo{
			Provider: "apple", ExternalID: "000002.8a1d4c72b9e3f5061728394a5b6c7d8e.1425",
		}, "apple_000002.8a1d4c72b9e3f5061728394a5b6c7d8e.1425", false},
		{"local part too short to be a name", &social.UserInfo{
			Provider: "okta", ExternalID: "u7", Email: "a@b.co",
		}, "okta_u7", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			idc := newRuleBoundIdentity()
			h := newSocialCreatorHarness(t, idc)

			tenantID := uuid.New()
			userID, err := h.createSocialUser(context.Background(), tenantID, c.info)
			if err != nil {
				t.Fatalf("create the account: %v", err)
			}
			created, err := idc.GetUserByID(context.Background(), tenantID, userID)
			if err != nil || created == nil {
				t.Fatalf("the account was not created: %v", err)
			}
			if created.Username != c.want {
				t.Fatalf("username: got %q, want %q", created.Username, c.want)
			}
			if strings.Contains(created.Username, "@") || created.Email != c.info.Email {
				t.Fatalf("username %q / address %q: the address must stay the address", created.Username, created.Email)
			}
			// The address is the person's only because the provider says so:
			// it is recorded as verified then, and not otherwise.
			if created.EmailVerified != c.verified || idc.verified[userID] != c.verified {
				t.Fatalf("address recorded as verified: account %v, mark %v; want %v", created.EmailVerified, idc.verified[userID], c.verified)
			}
		})
	}
}

// The local part of an address is a name anybody can register. When another
// account already holds it, the new account takes the name with a tag of the
// identity's own id - the same tag every time - and the other account is left
// alone.
func TestCreateSocialUser_ANameThatIsTakenGetsTheIdentityTag(t *testing.T) {
	idc := newRuleBoundIdentity()
	h := newSocialCreatorHarness(t, idc)
	tenantID := uuid.New()
	somebody := &service.UserInfo{ID: uuid.New(), TenantID: tenantID, Username: "ann", Email: "someone-else@example.com", Status: "active"}
	idc.AddUser(somebody)
	idc.byName["ann"] = true

	userID, err := h.createSocialUser(context.Background(), tenantID, annTheAppleUser)
	if err != nil {
		t.Fatalf("create the account under a taken name: %v", err)
	}
	want := "ann-" + socialUsernameTag(annTheAppleUser)
	created, err := idc.GetUserByID(context.Background(), tenantID, userID)
	if err != nil || created == nil || created.Username != want {
		t.Fatalf("the account: %v %v, want the username %q", created, err, want)
	}
	if len(idc.attempts) != 2 || idc.attempts[0] != "ann" || idc.attempts[1] != want {
		t.Fatalf("names tried: %v, want [ann %s]", idc.attempts, want)
	}
	if somebody.Username != "ann" || userID == somebody.ID {
		t.Fatalf("the account that held the name was changed: %q %s", somebody.Username, somebody.ID)
	}
}

// A tag tells names apart, not addresses. When the identity's address already
// belongs to an account, the second attempt is refused like the first and the
// error says so: the person has to sign in to that account instead.
func TestCreateSocialUser_AnAddressThatIsTakenStaysTaken(t *testing.T) {
	idc := newRuleBoundIdentity()
	h := newSocialCreatorHarness(t, idc)
	idc.byAddress[annTheAppleUser.Email] = true

	_, err := h.createSocialUser(context.Background(), uuid.New(), annTheAppleUser)
	if !errors.Is(err, service.ErrIdentityConflict) {
		t.Fatalf("an address that is taken: got %v, want the conflict", err)
	}
	if len(idc.attempts) != 2 {
		t.Fatalf("names tried: %v, want the name and the tagged name", idc.attempts)
	}
}

// The name of an identity is the same every time, whatever it is built from,
// and it is always one the identity service accepts.
func TestSocialUsername_IsANameAndAlwaysTheSame(t *testing.T) {
	for _, info := range []*social.UserInfo{
		annTheAppleUser,
		{Provider: "google", ExternalID: "g-1", Email: "  @Example.com"},
		{Provider: "apple", ExternalID: "x"},
		{Provider: "a-very-long-provider-name", ExternalID: strings.Repeat("0123456789abcdef", 8)},
		{Provider: "okta", ExternalID: "u7", Email: "+15551234567@phone.example"},
	} {
		for _, tag := range []string{"", socialUsernameTag(info)} {
			name := socialUsername(info, tag)
			if name != socialUsername(info, tag) {
				t.Fatalf("%q is not stable", name)
			}
			if strings.ContainsAny(name, "@ \t\n\r") || strings.HasPrefix(name, "+") ||
				len(name) < socialUsernameMinLen || len(name) > socialUsernameMaxLen ||
				strings.Trim(name, "._-") != name {
				t.Fatalf("%q is not a name the identity service accepts (tag %q)", name, tag)
			}
		}
	}
	if socialUsernameTag(annTheAppleUser) == socialUsernameTag(&social.UserInfo{Provider: "apple", ExternalID: "someone-else"}) {
		t.Fatal("two identities share a tag")
	}
}
