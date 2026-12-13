package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	githubredis "github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/pkg/authprovider"
	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// Three answers of the password check that are not "the password is wrong":
// the audit event of a locked account, the address limit, and an account that
// has no password at all.

// auditResults are the results the audit store's enum takes.
var auditResults = []string{"success", "failure", "denied"}

func TestLockedSignInEvent_IsOneTheAuditStoreTakes(t *testing.T) {
	tenantID := uuid.New()
	event := lockedSignInEvent(tenantID, "ada", "203.0.113.7")
	stored := false
	for _, result := range auditResults {
		stored = stored || event.Result == result
	}
	if !stored {
		t.Errorf("result = %q: the audit store takes %v only, so the event would be lost", event.Result, auditResults)
	}
	if event.Action != "user.login" || event.TenantID != tenantID || event.ActorName != "ada" || event.IPAddress != "203.0.113.7" {
		t.Errorf("event = %+v: want user.login for ada in %s from 203.0.113.7", event, tenantID)
	}
	if event.Metadata["reason"] != "account_locked" {
		t.Errorf("reason = %v, want account_locked kept beside the result", event.Metadata["reason"])
	}
}

// realLoginHandler is the ordinary login handler over a real AuthService, as
// the linking tests build it: miniredis, the local credential provider for one
// account, an in-memory identity client. perMinute is the address's limit.
func realLoginHandler(t *testing.T, tenantID uuid.UUID, username string, perMinute int) (*Handler, *githubredis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := githubredis.NewClient(&githubredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	hash, err := ggidcrypto.HashPassword(linkingPassword)
	if err != nil {
		t.Fatal(err)
	}
	userID := uuid.New()
	chain := authprovider.NewChain(authprovider.NewLocalProvider(&linkingCredentialStore{
		tenantID: tenantID,
		cred: &authprovider.LocalCredential{
			UserID: userID, Username: username, Email: username + "@example.com",
			Status: "active", PasswordHash: hash,
		},
	}))
	idc := service.NewNoopIdentityClient()
	idc.AddUser(&service.UserInfo{
		ID: userID, TenantID: tenantID, Username: username, Email: username + "@example.com",
		Status: "active", EmailVerified: true,
	})
	cfg := conf.Default()
	cfg.RateLimit.LoginPerMinute = perMinute
	h := &Handler{
		authSvc: service.NewAuthService(cfg, chain, nil, nil, nil, nil, service.NewRateLimiter(rdb), idc, nil),
		rdb:     rdb,
	}
	return h, rdb
}

func passwordLogin(t *testing.T, tenantID uuid.UUID, username, password string) *http.Request {
	t.Helper()
	body, err := json.Marshal(loginRequest{Username: username, Password: password, TenantID: tenantID.String()})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/verify", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestLogin_AddressLimitIsNotAFailedSignIn(t *testing.T) {
	tenantID := uuid.New()
	h, _ := realLoginHandler(t, tenantID, "ada", 2)
	post := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.verifyCredentials(w, passwordLogin(t, tenantID, "ada", linkingPassword))
		return w
	}
	for i := 1; i <= 2; i++ {
		if w := post(); w.Code != http.StatusOK {
			t.Fatalf("sign-in %d with the right password: got %d %s", i, w.Code, w.Body.String())
		}
	}
	w := post()
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), `"code":"rate_limited"`) {
		t.Fatalf("the third sign-in inside a minute, right password: got %d %s, want 429 rate_limited", w.Code, w.Body.String())
	}
	if got, want := h.authSvc.RemainingLoginAttempts(context.Background(), tenantID, "ada"), h.authSvc.MaxLoginAttempts(); got != want {
		t.Fatalf("a sign-in the limiter refused was charged to the account: %d of %d attempts left", got, want)
	}
}

func TestLogin_LimiterOutOfReachIsNotALimit(t *testing.T) {
	tenantID := uuid.New()
	h, rdb := realLoginHandler(t, tenantID, "ada", 60)
	if err := rdb.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{
		TenantID: tenantID, IsolationLevel: ggidtenant.IsolationShared,
	})
	_, _, err := h.authSvc.VerifyCredentials(ctx, "ada", linkingPassword, "203.0.113.7")
	if !errors.Is(err, service.ErrRateLimitUnavailable) || errors.Is(err, service.ErrRateLimited) {
		t.Fatalf("limiter out of reach: err = %v, want ErrRateLimitUnavailable and not ErrRateLimited", err)
	}
}

func TestSocialLinking_BindSaysWhenTheAccountHasNoPassword(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	account := f.useRealLogin(t, "ada", false)
	f.h.socialPasswordlessAccount = func(_ context.Context, _ uuid.UUID, identifier string) bool { return identifier == "nobody" }
	state := f.choicePage(t, true)

	w := linkingProvision(f.h, map[string]string{"state": state, "action": "bind", "username": "nobody", "password": "any password"})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error_code":"password_not_set"`) {
		t.Fatalf("bind to an account without a password: got %d %s, want 400 password_not_set", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 {
		t.Fatalf("a bind to an account without a password signed someone in: %d tickets", f.ticketCalls)
	}
	if got, want := f.h.authSvc.RemainingLoginAttempts(context.Background(), f.tenantID, "nobody"), f.h.authSvc.MaxLoginAttempts(); got != want {
		t.Fatalf("the refused bind was charged to the account: %d of %d attempts left", got, want)
	}

	// An account with a password is proven with it, as before.
	linkingRedirect(t, linkingProvision(f.h, map[string]string{"state": state, "action": "bind", "username": "ada", "password": linkingPassword}))
	if f.ticketCalls != 1 || f.ticketUser != account {
		t.Fatalf("after the password: tickets %d for %s, want 1 for %s", f.ticketCalls, f.ticketUser, account)
	}
}
