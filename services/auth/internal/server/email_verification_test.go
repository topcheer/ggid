package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	githubredis "github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/pkg/authprovider"
	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/service"
)

const (
	verificationAddress  = "ada@example.com"
	verificationUsername = "ada"
	verificationPassword = "correct horse battery staple"
)

// handlerMailer records what the handler under test mails.
type handlerMailer struct {
	mails chan [3]string
}

func (m *handlerMailer) Send(_ context.Context, to, subject, body string) error {
	m.mails <- [3]string{to, subject, body}
	return nil
}

// verificationIdentity is the in-memory identity service plus a lookup by
// address, which the in-memory one does not have.
type verificationIdentity struct {
	*service.NoopIdentityClient
	byAddress map[string]*service.UserInfo
}

func (v *verificationIdentity) GetUser(_ context.Context, _ uuid.UUID, identifier string) (*service.UserInfo, error) {
	if u, ok := v.byAddress[strings.ToLower(identifier)]; ok {
		return u, nil
	}
	return nil, fmt.Errorf("user not found")
}

// verificationHarness is the production login path over an account whose
// address is not verified, in a deployment that requires verification.
type verificationHarness struct {
	h        *Handler
	svc      *service.AuthService
	tenantID uuid.UUID
	account  *service.UserInfo
	mailer   *handlerMailer
}

func newVerificationHarness(t *testing.T) *verificationHarness {
	t.Helper()
	for _, env := range []string{"GGID_ENV", "DEV_MODE", "GGID_DEV_MODE"} {
		t.Setenv(env, "")
	}
	t.Setenv("CONSOLE_BASE_URL", "https://console.example.com/")

	tenantID, userID := uuid.New(), uuid.New()
	mr := miniredis.RunT(t)
	rdb := githubredis.NewClient(&githubredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hash, err := ggidcrypto.HashPassword(verificationPassword)
	if err != nil {
		t.Fatal(err)
	}
	chain := authprovider.NewChain(authprovider.NewLocalProvider(&linkingCredentialStore{
		tenantID: tenantID,
		cred: &authprovider.LocalCredential{
			UserID: userID, Username: verificationUsername, Email: verificationAddress,
			Status: "active", PasswordHash: hash,
		},
	}))
	idc := &verificationIdentity{NoopIdentityClient: service.NewNoopIdentityClient(), byAddress: map[string]*service.UserInfo{}}
	account := &service.UserInfo{
		ID: userID, TenantID: tenantID, Username: verificationUsername, Email: verificationAddress, Status: "active",
	}
	idc.AddUser(account)
	idc.byAddress[verificationAddress] = account
	idc.byAddress[verificationUsername] = account

	cfg := conf.Default()
	cfg.RequireEmailVerification = true
	cfg.RateLimit.LoginPerMinute = 60
	f := &verificationHarness{
		tenantID: tenantID,
		account:  account,
		mailer:   &handlerMailer{mails: make(chan [3]string, 16)},
	}
	f.svc = service.NewAuthService(cfg, chain, nil, nil, nil, nil, service.NewRateLimiter(rdb), idc, nil)
	f.svc.SetEmailSender(f.mailer)
	f.h = &Handler{authSvc: f.svc, rdb: rdb}
	// The real entry point: routing and the tenant injection from the
	// X-Tenant-ID header, as the gateway delivers requests.
	f.h.registerRoutes()
	return f
}

// do sends a request to the service the way the gateway delivers it.
func (f *verificationHarness) do(method, target string, body any, accept, lang string) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Tenant-ID", f.tenantID.String())
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	return w
}

func (f *verificationHarness) login(password string) *httptest.ResponseRecorder {
	return f.do(http.MethodPost, "/api/v1/auth/verify",
		map[string]string{"username": verificationUsername, "password": password}, "", "")
}

func (f *verificationHarness) resend(body any) *httptest.ResponseRecorder {
	return f.do(http.MethodPost, "/api/v1/auth/send-verification", body, "", "")
}

var verificationLinkRe = regexp.MustCompile(`verify-email\?token=([A-Za-z0-9_%.-]+)`)

// requestLink asks for a new link and returns the token it carries, as it
// appears in the address.
func (f *verificationHarness) requestLink(t *testing.T) string {
	t.Helper()
	w := f.resend(map[string]string{"email": verificationAddress})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"sent"`) {
		t.Fatalf("send-verification: got %d %s", w.Code, w.Body.String())
	}
	select {
	case mail := <-f.mailer.mails:
		m := verificationLinkRe.FindStringSubmatch(mail[2])
		if mail[0] != verificationAddress || m == nil ||
			!strings.Contains(mail[2], "https://console.example.com/api/v1/auth/verify-email?token="+m[1]) {
			t.Fatalf("the mail must carry the link for the account's address, got %q", mail)
		}
		return m[1]
	case <-time.After(5 * time.Second):
		t.Fatal("no verification mail was sent")
		return ""
	}
}

func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("answer is not a JSON object: %v (%s)", err, w.Body.String())
	}
	return out
}

func TestEmailVerification_TheAccountSignsInOnlyAfterTheLink(t *testing.T) {
	f := newVerificationHarness(t)

	// Before: the right password is refused, and the refusal says why.
	w := f.login(verificationPassword)
	if body := decodeBody(t, w); w.Code != http.StatusForbidden || body["code"] != "email_verification_required" {
		t.Fatalf("unverified account with the right password: got %d %s, want 403 email_verification_required", w.Code, w.Body.String())
	}
	if w := f.login("wrong password"); w.Code != http.StatusUnauthorized {
		t.Fatalf("unverified account with a wrong password: got %d, want 401", w.Code)
	}

	token := f.requestLink(t)

	// The link, opened by an API client.
	w = f.do(http.MethodGet, "/api/v1/auth/verify-email?token="+token, nil, "", "")
	if body := decodeBody(t, w); w.Code != http.StatusOK || body["status"] != "verified" {
		t.Fatalf("open the link: got %d %s, want 200 verified", w.Code, w.Body.String())
	}
	if !f.account.EmailVerified {
		t.Fatal("the address is not recorded as verified")
	}

	// After: the same password signs in.
	if w := f.login(verificationPassword); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"user_id":"`+f.account.ID.String()+`"`) {
		t.Fatalf("verified account: got %d %s, want 200", w.Code, w.Body.String())
	}

	// The link works once.
	w = f.do(http.MethodGet, "/api/v1/auth/verify-email?token="+token, nil, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a used link: got %d, want 401", w.Code)
	}
}

func TestEmailVerification_TheLinkShowsAPageInABrowser(t *testing.T) {
	f := newVerificationHarness(t)

	w := f.do(http.MethodGet, "/api/v1/auth/verify-email?token="+f.requestLink(t), nil, "text/html,application/xhtml+xml", "zh-CN")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("browser opening the link: got %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	page := w.Body.String()
	if !strings.Contains(page, "邮箱已验证") {
		t.Fatalf("the page does not say the address is verified: %s", page)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("the page must not be cached or leak its address: %v", w.Header())
	}

	// A link that no longer valid gets its own page, not an error body.
	used := f.requestLink(t)
	f.do(http.MethodGet, "/api/v1/auth/verify-email?token="+used, nil, "", "")
	w = f.do(http.MethodGet, "/api/v1/auth/verify-email?token="+used, nil, "text/html", "en")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "no longer valid") {
		t.Fatalf("browser opening a used link: got %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), used) {
		t.Fatal("the page must not echo the token")
	}
}

func TestEmailVerification_JSONFormsOfTheLink(t *testing.T) {
	f := newVerificationHarness(t)

	token := f.requestLink(t)
	raw, err := url.QueryUnescape(token)
	if err != nil {
		t.Fatal(err)
	}
	w := f.do(http.MethodPost, "/api/v1/auth/email/verify", map[string]string{"token": raw}, "", "")
	if w.Code != http.StatusOK || !f.account.EmailVerified {
		t.Fatalf("POST /email/verify: got %d %s, verified=%v", w.Code, w.Body.String(), f.account.EmailVerified)
	}

	f.account.EmailVerified = false
	w = f.do(http.MethodPost, "/api/v1/auth/verify-email", map[string]string{"token": f.requestLink(t)}, "", "")
	if w.Code != http.StatusOK || !f.account.EmailVerified {
		t.Fatalf("POST /verify-email: got %d %s, verified=%v", w.Code, w.Body.String(), f.account.EmailVerified)
	}

	for name, target := range map[string]string{
		"GET without a token":  "/api/v1/auth/verify-email",
		"POST without a token": "/api/v1/auth/email/verify",
	} {
		method := http.MethodGet
		if strings.HasPrefix(name, "POST") {
			method = http.MethodPost
		}
		if w := f.do(method, target, nil, "", ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", name, w.Code)
		}
	}
}

func TestSendVerification_AnswersTheSameWhateverTheCallerKnows(t *testing.T) {
	f := newVerificationHarness(t)

	// An address that has no account.
	w := f.resend(map[string]string{"email": "nobody@example.com"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"sent"`) {
		t.Fatalf("unknown address: got %d %s, want the same answer as for a known one", w.Code, w.Body.String())
	}
	select {
	case mail := <-f.mailer.mails:
		t.Fatalf("mail was sent for an unknown address: %q", mail)
	case <-time.After(150 * time.Millisecond):
	}

	// A user id paired with somebody else's address: nothing is mailed there.
	w = f.resend(map[string]string{"user_id": f.account.ID.String(), "email": "someone-else@example.com"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"sent"`) {
		t.Fatalf("mismatched address: got %d %s", w.Code, w.Body.String())
	}
	select {
	case mail := <-f.mailer.mails:
		t.Fatalf("mail was sent to an address that is not the account's: %q", mail)
	case <-time.After(150 * time.Millisecond):
	}

	// A user id alone mails the account's own address.
	w = f.resend(map[string]string{"user_id": f.account.ID.String()})
	if w.Code != http.StatusOK {
		t.Fatalf("user id alone: got %d %s", w.Code, w.Body.String())
	}
	select {
	case mail := <-f.mailer.mails:
		if mail[0] != verificationAddress {
			t.Fatalf("mail went to %q, want the account's address", mail[0])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no mail for the account")
	}

	for _, bad := range []map[string]string{{}, {"user_id": "not-a-uuid"}} {
		if w := f.resend(bad); w.Code != http.StatusBadRequest {
			t.Errorf("request %v: got %d, want 400", bad, w.Code)
		}
	}
}

func TestSendVerification_IsBounded(t *testing.T) {
	f := newVerificationHarness(t)
	for i := 0; i < 3; i++ {
		if w := f.resend(map[string]string{"email": verificationAddress}); w.Code != http.StatusOK {
			t.Fatalf("request %d: got %d", i+1, w.Code)
		}
	}
	if w := f.resend(map[string]string{"email": verificationAddress}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("a fourth link to one address in a minute: got %d, want 429", w.Code)
	}
}

func TestSendVerification_ByTheUsernameTheLoginPageCollects(t *testing.T) {
	f := newVerificationHarness(t)

	// The hosted login page sends what the person typed into its username
	// box. A username names the account; the link still goes to its address,
	// and the account signs in once it is opened.
	w := f.resend(map[string]string{"username": verificationUsername})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"sent"`) {
		t.Fatalf("by username: got %d %s", w.Code, w.Body.String())
	}
	var mail [3]string
	select {
	case mail = <-f.mailer.mails:
	case <-time.After(5 * time.Second):
		t.Fatal("no mail for the account named by its username")
	}
	m := verificationLinkRe.FindStringSubmatch(mail[2])
	if mail[0] != verificationAddress || len(m) < 2 {
		t.Fatalf("the mail must carry the link for the account's address, got %q", mail)
	}
	if w := f.do(http.MethodGet, "/api/v1/auth/verify-email?token="+m[1], nil, "", ""); w.Code != http.StatusOK {
		t.Fatalf("open the link: got %d %s, want 200", w.Code, w.Body.String())
	}
	if w := f.login(verificationPassword); w.Code != http.StatusOK {
		t.Fatalf("verified account: got %d %s, want 200", w.Code, w.Body.String())
	}
}

func TestSendVerification_AnswersTheSameForEveryUsername(t *testing.T) {
	f := newVerificationHarness(t)

	// A username that has no account.
	w := f.resend(map[string]string{"username": "nobody"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"sent"`) {
		t.Fatalf("unknown username: got %d %s, want the same answer as for a known one", w.Code, w.Body.String())
	}
	select {
	case mail := <-f.mailer.mails:
		t.Fatalf("mail was sent for an unknown username: %q", mail)
	case <-time.After(150 * time.Millisecond):
	}

	// A username next to an address that is not the account's: nothing is
	// mailed there.
	w = f.resend(map[string]string{"username": verificationUsername, "email": "someone-else@example.com"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"sent"`) {
		t.Fatalf("username with somebody else's address: got %d %s", w.Code, w.Body.String())
	}
	select {
	case mail := <-f.mailer.mails:
		t.Fatalf("mail was sent for a username paired with another address: %q", mail)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestSendVerification_IsBoundedByEveryWayOfNamingTheAccount(t *testing.T) {
	byUsername := func(*verificationHarness) map[string]string {
		return map[string]string{"username": verificationUsername}
	}
	byUserID := func(f *verificationHarness) map[string]string {
		return map[string]string{"user_id": f.account.ID.String()}
	}
	// A user id with a different username every time: the username does not
	// select the account here, so it must not open a fresh bound either.
	n := 0
	byUserIDAndVaryingUsername := func(f *verificationHarness) map[string]string {
		n++
		return map[string]string{"user_id": f.account.ID.String(), "username": fmt.Sprintf("name-%d", n)}
	}
	for _, c := range []struct {
		name string
		body func(*verificationHarness) map[string]string
	}{{"username", byUsername}, {"user id", byUserID}, {"user id, username varied", byUserIDAndVaryingUsername}} {
		t.Run(c.name, func(t *testing.T) {
			f := newVerificationHarness(t)
			for i := 0; i < 3; i++ {
				if w := f.resend(c.body(f)); w.Code != http.StatusOK {
					t.Fatalf("request %d: got %d %s", i+1, w.Code, w.Body.String())
				}
			}
			if w := f.resend(c.body(f)); w.Code != http.StatusTooManyRequests {
				t.Fatalf("a fourth link to one account in a minute: got %d, want 429", w.Code)
			}
		})
	}
}

func TestSendVerification_WithoutAMailerIsRefused(t *testing.T) {
	f := newVerificationHarness(t)
	f.svc.SetEmailSender(nil)

	// Before the lookup: the answer must not tell an address or a username apart.
	for _, body := range []map[string]string{
		{"email": verificationAddress}, {"email": "nobody@example.com"},
		{"username": verificationUsername}, {"username": "nobody"},
	} {
		if w := f.resend(body); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("request %v without a mailer: got %d %s, want 503", body, w.Code, w.Body.String())
		}
	}
}
