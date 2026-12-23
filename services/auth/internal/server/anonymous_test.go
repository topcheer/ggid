package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	githubredis "github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/authprovider"
	"github.com/ggid/ggid/services/auth/internal/conf"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// POST /api/v1/auth/anonymous (R279): the device's user is found or made,
// the ticket is minted for it and redeemed with the auth-ticket grant, and
// the answer is the OAuth token set under the user's sub.

const anonymousTestClient = "device-app"

// fakeAnonymousStore is the database of the tests: which client_ids are
// public clients of the tenant, and the anonymous user of each device.
type fakeAnonymousStore struct {
	publicClients map[string]bool
	users         map[string]uuid.UUID
	clientLookups int
	findCalls     int
	lastDevice    string
}

func newFakeAnonymousStore() *fakeAnonymousStore {
	return &fakeAnonymousStore{
		publicClients: map[string]bool{anonymousTestClient: true},
		users:         map[string]uuid.UUID{},
	}
}

func (f *fakeAnonymousStore) PublicClientExists(_ context.Context, _ uuid.UUID, clientID string) (bool, error) {
	f.clientLookups++
	return f.publicClients[clientID], nil
}

func (f *fakeAnonymousStore) FindOrCreateAnonymousUser(_ context.Context, _ uuid.UUID, deviceID string) (uuid.UUID, bool, error) {
	f.findCalls++
	f.lastDevice = deviceID
	if id, ok := f.users[deviceID]; ok {
		return id, false, nil
	}
	id := uuid.New()
	f.users[deviceID] = id
	return id, true, nil
}

// auditSink records what the endpoint publishes.
type auditSink struct {
	mu     sync.Mutex
	events []audit.Event
}

func (s *auditSink) PublishAsync(ev audit.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

func (s *auditSink) actions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.events))
	for _, ev := range s.events {
		out = append(out, ev.Action)
	}
	return out
}

// redeemedTicket is what the redeemer was handed.
type redeemedTicket struct {
	tenantID uuid.UUID
	clientID string
	ticket   string
	scopes   []string
}

type anonymousHarness struct {
	h        *Handler
	store    *fakeAnonymousStore
	mr       *miniredis.Miniredis
	events   *auditSink
	redeemed []redeemedTicket
}

func newAnonymousHarness(t *testing.T) *anonymousHarness {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := githubredis.NewClient(&githubredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	f := &anonymousHarness{
		store:  newFakeAnonymousStore(),
		mr:     mr,
		events: &auditSink{},
	}
	// The redeemer stands in for the OAuth token endpoint: it checks that
	// the ticket it is handed is the one the auth service wrote, for the
	// user, the tenant and the scopes, and answers a token set.
	f.h = &Handler{
		authSvc: service.NewAuthService(conf.Default(), authprovider.NewChain(), nil, nil, nil, nil, service.NewRateLimiter(rdb), nil, nil),
		rdb:     rdb,
	}
	f.h.anonymousStore = f.store
	f.h.anonymousAuditSink = f.events
	f.h.ticketRedeemer = func(_ context.Context, tenantID uuid.UUID, clientID, ticket string) (*anonymousTokenSet, error) {
		var data struct {
			UserID   string   `json:"user_id"`
			TenantID string   `json:"tenant_id"`
			Scopes   []string `json:"scopes"`
		}
		raw, err := mr.Get("auth_ticket:" + ticket)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			return nil, err
		}
		if data.TenantID != tenantID.String() {
			t.Errorf("ticket tenant %s, redeemed as %s", data.TenantID, tenantID)
		}
		f.redeemed = append(f.redeemed, redeemedTicket{tenantID: tenantID, clientID: clientID, ticket: ticket, scopes: data.Scopes})
		return &anonymousTokenSet{
			AccessToken: "at-" + ticket[:8], RefreshToken: "rt-" + ticket[:8], IDToken: "idt-" + ticket[:8],
			TokenType: "Bearer", ExpiresIn: 900, Scope: strings.Join(data.Scopes, " "),
		}, nil
	}
	return f
}

func (f *anonymousHarness) post(t *testing.T, body string, tenant *uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/anonymous", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if tenant != nil {
		r.Header.Set("X-Tenant-ID", tenant.String())
	}
	w := httptest.NewRecorder()
	f.h.anonymousSession(w, r)
	return w
}

func anonymousBody(deviceID, platform, clientID string) string {
	b, _ := json.Marshal(map[string]string{"device_id": deviceID, "platform": platform, "client_id": clientID})
	return string(b)
}

const anonymousTestDevice = "7f3a9c2e-1b4d-4e6a-9c8d-0a1b2c3d4e5f"

func TestAnonymousSession_CreatesTheUserAndAnswersTheTokenSet(t *testing.T) {
	f := newAnonymousHarness(t)
	tenant := uuid.New()

	w := f.post(t, anonymousBody(anonymousTestDevice, "ios", anonymousTestClient), &tenant)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d answer %s, want 200", w.Code, w.Body.String())
	}
	var got anonymousResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	sub, err := uuid.Parse(got.Sub)
	if err != nil {
		t.Fatalf("sub %q is not a UUID", got.Sub)
	}
	if id := f.store.users[anonymousTestDevice]; id != sub {
		t.Errorf("sub %s, want the device's user %s", sub, id)
	}
	if got.AccessToken == "" || got.RefreshToken == "" || got.IDToken == "" {
		t.Errorf("expected access, refresh and id tokens, got %+v", got)
	}
	if got.TokenType != "Bearer" || got.ExpiresIn != 900 || got.Scope != "openid profile offline_access" {
		t.Errorf("unexpected token set %+v", got)
	}

	// The ticket was minted for that user and redeemed with the client and
	// the tenant of the request.
	if len(f.redeemed) != 1 {
		t.Fatalf("redeemed %d tickets, want one", len(f.redeemed))
	}
	if f.redeemed[0].clientID != anonymousTestClient || f.redeemed[0].tenantID != tenant {
		t.Errorf("redeemed for client %q tenant %s, want %q %s", f.redeemed[0].clientID, f.redeemed[0].tenantID, anonymousTestClient, tenant)
	}
	if strings.Join(f.redeemed[0].scopes, " ") != "openid profile offline_access" {
		t.Errorf("ticket scopes %v", f.redeemed[0].scopes)
	}
	if f.store.lastDevice != anonymousTestDevice {
		t.Errorf("looked up device %q", f.store.lastDevice)
	}
	if actions := f.events.actions(); strings.Join(actions, ",") != "anonymous.created,anonymous.token_issued" {
		t.Errorf("audit actions %v, want anonymous.created then anonymous.token_issued", actions)
	}
}

func TestAnonymousSession_SameDeviceGetsTheSameSub(t *testing.T) {
	f := newAnonymousHarness(t)
	tenant := uuid.New()

	first := f.post(t, anonymousBody(anonymousTestDevice, "android", anonymousTestClient), &tenant)
	second := f.post(t, anonymousBody(anonymousTestDevice, "android", anonymousTestClient), &tenant)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("statuses %d and %d, want 200 twice", first.Code, second.Code)
	}
	var a, b anonymousResponse
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	if a.Sub == "" || a.Sub != b.Sub {
		t.Errorf("second call answered sub %q, want the first one %q", b.Sub, a.Sub)
	}
	if a.AccessToken == b.AccessToken {
		t.Error("the second call must answer fresh tokens, not the first call's")
	}
	// Only the first call made the row; both issued tokens.
	if actions := f.events.actions(); strings.Join(actions, ",") != "anonymous.created,anonymous.token_issued,anonymous.token_issued" {
		t.Errorf("audit actions %v", actions)
	}
}

func TestAnonymousSession_RefusesInvalidInput(t *testing.T) {
	f := newAnonymousHarness(t)
	tenant := uuid.New()
	long := strings.Repeat("a", 129)

	cases := []struct {
		name   string
		body   string
		tenant *uuid.UUID
	}{
		{"device_id too short", anonymousBody("abc", "ios", anonymousTestClient), &tenant},
		{"device_id too long", anonymousBody(long, "ios", anonymousTestClient), &tenant},
		{"device_id with a space", anonymousBody("device id 12345", "ios", anonymousTestClient), &tenant},
		{"device_id with control characters", anonymousBody("device\x00id1234567", "ios", anonymousTestClient), &tenant},
		{"device_id not ASCII", anonymousBody("appareil-\xc3\xa90123456", "ios", anonymousTestClient), &tenant},
		{"unknown platform", anonymousBody(anonymousTestDevice, "windows", anonymousTestClient), &tenant},
		{"missing platform", anonymousBody(anonymousTestDevice, "", anonymousTestClient), &tenant},
		{"malformed body", "{not json", &tenant},
		{"missing tenant", anonymousBody(anonymousTestDevice, "ios", anonymousTestClient), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := f.post(t, tc.body, tc.tenant)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status %d answer %s, want 400", w.Code, w.Body.String())
			}
		})
	}
	if f.store.findCalls != 0 || len(f.redeemed) != 0 {
		t.Errorf("an invalid request reached the database (%d lookups) or the token endpoint (%d redemptions)", f.store.findCalls, len(f.redeemed))
	}
}

func TestAnonymousSession_UnknownOrNonPublicClientIs404(t *testing.T) {
	f := newAnonymousHarness(t)
	tenant := uuid.New()
	f.store.publicClients["web-confidential"] = false // known, but not public

	for _, clientID := range []string{"no-such-client", "web-confidential", ""} {
		w := f.post(t, anonymousBody(anonymousTestDevice, "macos", clientID), &tenant)
		// The status the social flow answers for an app it does not know,
		// and the same for a client that is not public: nothing tells them
		// apart.
		if w.Code != http.StatusNotFound {
			t.Errorf("client %q: status %d answer %s, want 404", clientID, w.Code, w.Body.String())
		}
	}
	if f.store.findCalls != 0 || len(f.redeemed) != 0 {
		t.Errorf("an unknown client reached the user store (%d) or the token endpoint (%d)", f.store.findCalls, len(f.redeemed))
	}
}

func TestAnonymousSession_RateLimitPerDeviceIs429(t *testing.T) {
	f := newAnonymousHarness(t)
	tenant := uuid.New()
	for i := 0; i < 10; i++ {
		if w := f.post(t, anonymousBody(anonymousTestDevice, "ios", anonymousTestClient), &tenant); w.Code != http.StatusOK {
			t.Fatalf("call %d: status %d, want 200", i+1, w.Code)
		}
	}
	w := f.post(t, anonymousBody(anonymousTestDevice, "ios", anonymousTestClient), &tenant)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("the 11th call: status %d answer %s, want 429", w.Code, w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("expected a Retry-After header")
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body["code"] != "rate_limited" {
		t.Errorf("code %v, want rate_limited", body["code"])
	}
	if len(f.redeemed) != 10 {
		t.Errorf("redeemed %d tickets, want 10: the limited call must not mint", len(f.redeemed))
	}
}

func TestAnonymousSession_RateLimitPerSourceAddressIs429(t *testing.T) {
	f := newAnonymousHarness(t)
	tenant := uuid.New()
	// Eleven devices behind one address: the eleventh is over the limit
	// although its own device_id is fresh.
	for i := 0; i < 10; i++ {
		device := strings.Repeat("d", 8) + "-" + string(rune('a'+i)) + "-0000"
		if w := f.post(t, anonymousBody(device, "ios", anonymousTestClient), &tenant); w.Code != http.StatusOK {
			t.Fatalf("device %d: status %d, want 200", i+1, w.Code)
		}
	}
	w := f.post(t, anonymousBody(anonymousTestDevice, "ios", anonymousTestClient), &tenant)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d answer %s, want 429", w.Code, w.Body.String())
	}
}

func TestAnonymousSession_TokenIssuanceFailureIs503(t *testing.T) {
	f := newAnonymousHarness(t)
	tenant := uuid.New()
	f.h.ticketRedeemer = func(context.Context, uuid.UUID, string, string) (*anonymousTokenSet, error) {
		return nil, &redemptionError{}
	}
	w := f.post(t, anonymousBody(anonymousTestDevice, "ios", anonymousTestClient), &tenant)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d answer %s, want 503", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "access_token") {
		t.Error("a failed redemption must not answer tokens")
	}
	if len(f.events.actions()) != 0 {
		t.Errorf("audit actions %v, want none for a call that issued nothing", f.events.actions())
	}
}

type redemptionError struct{}

func (*redemptionError) Error() string { return "token endpoint answered 400: invalid_grant" }

func TestAnonymousSession_WithoutDatabaseIs503(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := githubredis.NewClient(&githubredis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	h := &Handler{
		authSvc: service.NewAuthService(conf.Default(), authprovider.NewChain(), nil, nil, nil, nil, service.NewRateLimiter(rdb), nil, nil),
		rdb:     rdb, // no pool, no store seam
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/anonymous", strings.NewReader(anonymousBody(anonymousTestDevice, "ios", anonymousTestClient)))
	r.Header.Set("X-Tenant-ID", uuid.NewString())
	w := httptest.NewRecorder()
	h.anonymousSession(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d answer %s, want 503", w.Code, w.Body.String())
	}
}

func TestAnonymousSession_MethodNotAllowed(t *testing.T) {
	f := newAnonymousHarness(t)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/anonymous", nil)
	w := httptest.NewRecorder()
	f.h.anonymousSession(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d, want 405", w.Code)
	}
}

func TestValidAnonymousDeviceID(t *testing.T) {
	ok := []string{"abcdefgh", anonymousTestDevice, strings.Repeat("x", 128), "device-ABC_123.456"}
	for _, id := range ok {
		if !validAnonymousDeviceID(id) {
			t.Errorf("%q should be valid", id)
		}
	}
	bad := []string{"", "short12", strings.Repeat("x", 129), "with space123", "tab\t1234567", "unicode-é12345"}
	for _, id := range bad {
		if validAnonymousDeviceID(id) {
			t.Errorf("%q should be invalid", id)
		}
	}
}

func TestAnonymousUsername_FitsThePolicy(t *testing.T) {
	for i := 0; i < 50; i++ {
		name := anonymousUsername()
		if len(name) != len("anon_")+16 || !strings.HasPrefix(name, "anon_") {
			t.Fatalf("username %q is not anon_<16 hex>", name)
		}
		hex := name[len("anon_"):]
		for _, c := range hex {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				t.Fatalf("username %q is not lowercase hex after anon_", name)
			}
		}
	}
}

// The production redeemer speaks the token endpoint's language: form-urlencoded
// auth-ticket grant with client_id and ticket, the tenant header, no secret.
func TestRedeemTicketAtOAuth_RequestAndResponse(t *testing.T) {
	tenant := uuid.New()
	var gotForm url.Values
	var gotTenant, gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = r.ParseForm()
		gotForm = r.PostForm
		gotTenant = r.Header.Get("X-Tenant-ID")
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at","token_type":"Bearer","expires_in":900,"refresh_token":"rt","id_token":"idt","scope":"openid profile offline_access"}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OAUTH_SERVICE_URL", srv.URL)

	h := &Handler{}
	out, err := h.redeemTicketAtOAuth(context.Background(), tenant, anonymousTestClient, "the-ticket")
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	if gotPath != "/oauth/token" {
		t.Errorf("path %q", gotPath)
	}
	if gotForm.Get("grant_type") != anonymousTicketGrant || gotForm.Get("ticket") != "the-ticket" || gotForm.Get("client_id") != anonymousTestClient {
		t.Errorf("form %v", gotForm)
	}
	if gotForm.Get("client_secret") != "" || gotAuth != "" {
		t.Error("the auth-ticket grant must carry no client secret")
	}
	if gotTenant != tenant.String() {
		t.Errorf("X-Tenant-ID %q, want %s", gotTenant, tenant)
	}
	if out.AccessToken != "at" || out.RefreshToken != "rt" || out.IDToken != "idt" || out.TokenType != "Bearer" || out.ExpiresIn != 900 {
		t.Errorf("decoded %+v", out)
	}
}

func TestRedeemTicketAtOAuth_OAuthErrorIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"invalid auth ticket"}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OAUTH_SERVICE_URL", srv.URL)

	h := &Handler{}
	out, err := h.redeemTicketAtOAuth(context.Background(), uuid.New(), anonymousTestClient, "spent")
	if err == nil || out != nil {
		t.Fatalf("expected an error for a 400 answer, got %+v / %v", out, err)
	}
	if !strings.Contains(err.Error(), "invalid auth ticket") {
		t.Errorf("the OAuth error body should reach the operator log: %v", err)
	}
}
