package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/pkg/authprovider"
	"github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/conf"
)

const verificationPassword = "correct horse battery staple"

// clientIP is the address the sign-in attempts come from (TEST-NET-3).
const clientIP = "203.0.113.7"

// verificationCredentialStore holds the one account the local provider
// knows. The hash is computed once per store.
type verificationCredentialStore struct {
	tenantID uuid.UUID
	userID   uuid.UUID
	username string
	hash     string
}

func (s *verificationCredentialStore) GetCredentialByUsername(_ context.Context, tenantID uuid.UUID, username string) (*authprovider.LocalCredential, error) {
	if tenantID != s.tenantID || !strings.EqualFold(username, s.username) {
		return nil, errors.New("credential not found")
	}
	return &authprovider.LocalCredential{
		UserID: s.userID, Username: s.username, Status: "active", PasswordHash: s.hash,
	}, nil
}

// verificationMailer records what the service mails, and when.
type verificationMailer struct {
	mails chan mailedVerification
}

type mailedVerification struct{ to, subject, body string }

func (m *verificationMailer) Send(_ context.Context, to, subject, body string) error {
	m.mails <- mailedVerification{to, subject, body}
	return nil
}

func newVerificationService(t *testing.T, identity IdentityClient) (*AuthService, *verificationMailer) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc := NewAuthService(&conf.Config{}, nil, nil, nil, nil, nil, NewRateLimiter(rdb), identity, nil)
	mailer := &verificationMailer{mails: make(chan mailedVerification, 8)}
	svc.SetEmailSender(mailer)
	return svc, mailer
}

func (m *verificationMailer) nextMail(t *testing.T) mailedVerification {
	t.Helper()
	select {
	case mail := <-m.mails:
		return mail
	case <-time.After(5 * time.Second):
		t.Fatal("no verification mail was sent")
		return mailedVerification{}
	}
}

// noMail asserts that nothing arrives for a while.
func (m *verificationMailer) noMail(t *testing.T) {
	t.Helper()
	select {
	case mail := <-m.mails:
		t.Fatalf("unexpected mail to %s", mail.to)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestCompleteEmailVerification_MarksTheUserVerified(t *testing.T) {
	tenantID, userID := uuid.New(), uuid.New()
	idc := NewNoopIdentityClient()
	idc.AddUser(&UserInfo{ID: userID, TenantID: tenantID, Email: "ada@example.com"})
	svc, mailer := newVerificationService(t, idc)
	ctx := context.Background()

	token, err := svc.SendVerificationEmail(ctx, tenantID, userID, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	mail := mailer.nextMail(t)
	if mail.to != "ada@example.com" || !strings.Contains(mail.body, "/api/v1/auth/verify-email?token="+token) {
		t.Fatalf("the mail must carry the link with the token, got %+v", mail)
	}
	if user, _ := idc.GetUserByID(ctx, tenantID, userID); user.EmailVerified {
		t.Fatal("the address is verified before the link is opened")
	}

	gotTenant, gotUser, err := svc.CompleteEmailVerification(ctx, token)
	if err != nil {
		t.Fatalf("CompleteEmailVerification: %v", err)
	}
	if gotTenant != tenantID || gotUser != userID {
		t.Fatalf("verified %s / %s, want %s / %s", gotTenant, gotUser, tenantID, userID)
	}
	if user, _ := idc.GetUserByID(ctx, tenantID, userID); !user.EmailVerified {
		t.Fatal("the address is not recorded as verified")
	}

	// A link works once.
	if _, _, err := svc.CompleteEmailVerification(ctx, token); !errors.Is(err, ErrVerificationTokenInvalid) {
		t.Fatalf("a used link must be refused with ErrVerificationTokenInvalid, got %v", err)
	}
	if _, _, err := svc.CompleteEmailVerification(ctx, "not-a-token"); !errors.Is(err, ErrVerificationTokenInvalid) {
		t.Fatalf("an unknown link must be refused with ErrVerificationTokenInvalid, got %v", err)
	}
}

// flakyIdentity refuses to record the verification the first time.
type flakyIdentity struct {
	*NoopIdentityClient
	refuse bool
}

func (f *flakyIdentity) MarkEmailVerified(ctx context.Context, tenantID, userID uuid.UUID, email string) error {
	if f.refuse {
		f.refuse = false
		return errors.New("identity service down")
	}
	return f.NoopIdentityClient.MarkEmailVerified(ctx, tenantID, userID, email)
}

func TestCompleteEmailVerification_KeepsTheLinkWhenRecordingFails(t *testing.T) {
	tenantID, userID := uuid.New(), uuid.New()
	idc := &flakyIdentity{NoopIdentityClient: NewNoopIdentityClient(), refuse: true}
	idc.AddUser(&UserInfo{ID: userID, TenantID: tenantID, Email: "ada@example.com"})
	svc, _ := newVerificationService(t, idc)
	ctx := context.Background()

	token, err := svc.SendVerificationEmail(ctx, tenantID, userID, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.CompleteEmailVerification(ctx, token); err == nil || errors.Is(err, ErrVerificationTokenInvalid) {
		t.Fatalf("a failed recording must not be reported as a bad link, got %v", err)
	}
	// The person opens the link again once the identity service is back.
	if _, gotUser, err := svc.CompleteEmailVerification(ctx, token); err != nil || gotUser != userID {
		t.Fatalf("the link must still work after the failure: user %s, err %v", gotUser, err)
	}
	if user, _ := idc.GetUserByID(ctx, tenantID, userID); !user.EmailVerified {
		t.Fatal("the address is not recorded as verified")
	}
}

func TestSendVerificationEmail_WithoutAMailerSendsNothing(t *testing.T) {
	for _, env := range []string{"GGID_ENV", "DEV_MODE", "GGID_DEV_MODE"} {
		t.Setenv(env, "")
	}
	tenantID, userID := uuid.New(), uuid.New()
	idc := NewNoopIdentityClient()
	svc, _ := newVerificationService(t, idc)
	svc.SetEmailSender(nil)

	if svc.EmailDeliveryAvailable() {
		t.Fatal("nothing can be delivered without a mailer outside development mode")
	}
	token, err := svc.SendVerificationEmail(context.Background(), tenantID, userID, "ada@example.com")
	if err != nil || token == "" {
		t.Fatalf("the token is still issued for development, got %q, %v", token, err)
	}
}

func TestCheckEmailVerificationLimit(t *testing.T) {
	idc := NewNoopIdentityClient()
	svc, _ := newVerificationService(t, idc)
	ctx := context.Background()
	tenantID := uuid.New()

	for i := 0; i < verificationMailPerAddress; i++ {
		if err := svc.CheckEmailVerificationLimit(ctx, tenantID, "ada@example.com", clientIP); err != nil {
			t.Fatalf("link %d to the same address refused: %v", i+1, err)
		}
	}
	// The address is matched without regard to case, and the budget is the
	// tenant's: the same address under another tenant is not affected.
	if err := svc.CheckEmailVerificationLimit(ctx, tenantID, "ADA@example.com", clientIP); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("one link too many to an address must be refused, got %v", err)
	}
	if err := svc.CheckEmailVerificationLimit(ctx, uuid.New(), "ada@example.com", "203.0.113.9"); err != nil {
		t.Fatalf("the same address under another tenant: %v", err)
	}

	// One client asking for links to many addresses is bounded as well.
	const many = "203.0.113.20"
	for i := 0; i < verificationMailPerClient; i++ {
		if err := svc.CheckEmailVerificationLimit(ctx, uuid.New(), fmt.Sprintf("user%d@example.com", i), many); err != nil {
			t.Fatalf("request %d from one client refused: %v", i+1, err)
		}
	}
	if err := svc.CheckEmailVerificationLimit(ctx, uuid.New(), "one-more@example.com", many); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("one request too many from a client must be refused, got %v", err)
	}
}

func TestVerifyCredentials_TellsAnUnverifiedAccountApart(t *testing.T) {
	// A tenant that requires verification, with an account whose address is
	// not verified: the password check itself succeeds, and the refusal
	// names the reason.
	tenantID, userID := uuid.New(), uuid.New()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := &verificationCredentialStore{
		tenantID: tenantID,
		userID:   userID,
		username: "ada",
	}
	if hash, err := crypto.HashPassword(verificationPassword); err != nil {
		t.Fatal(err)
	} else {
		store.hash = hash
	}
	chain := authprovider.NewChain(authprovider.NewLocalProvider(store))
	idc := NewNoopIdentityClient()
	idc.AddUser(&UserInfo{ID: userID, TenantID: tenantID, Username: "ada", Status: "active"})
	cfg := conf.Default()
	cfg.RequireEmailVerification = true
	svc := NewAuthService(cfg, chain, nil, nil, nil, nil, NewRateLimiter(rdb), idc, nil)
	ctx := tenant.WithContext(context.Background(), &tenant.Context{TenantID: tenantID, IsolationLevel: tenant.IsolationShared})

	_, _, err := svc.VerifyCredentials(ctx, "ada", verificationPassword, clientIP)
	if !errors.Is(err, ErrEmailVerificationRequired) {
		t.Fatalf("an unverified account must be refused with ErrEmailVerificationRequired, got %v", err)
	}

	idc.MarkEmailVerified(ctx, tenantID, userID, "")
	if _, _, err := svc.VerifyCredentials(ctx, "ada", verificationPassword, clientIP); err != nil {
		t.Fatalf("once verified the same password signs in: %v", err)
	}
}
