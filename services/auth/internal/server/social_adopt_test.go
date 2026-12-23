package server

// action=adopt at the account choice (R279 part B): the device's anonymous
// session becomes the account of the provider identity, under the same id.

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// fakeAdopter is the anonymousAdopter seam: it records the one call and
// answers what the test says.
type fakeAdopter struct {
	calls  int
	tenant uuid.UUID
	user   uuid.UUID
	info   *social.UserInfo
	err    error
}

func (a *fakeAdopter) AdoptAnonymousUser(_ context.Context, tenantID, userID uuid.UUID, info *social.UserInfo) error {
	a.calls++
	a.tenant, a.user, a.info = tenantID, userID, info
	return a.err
}

// adoptHarness is the account choice with the adopt seams in place: a
// bearer the test names, and the adopter above.
type adoptHarness struct {
	*linkingHarness
	who       bearerIdentity
	bearerErr error
	adopter   *fakeAdopter
	events    *auditSink
}

func newAdoptHarness(t *testing.T) *adoptHarness {
	t.Helper()
	f := &adoptHarness{
		linkingHarness: newLinkingFormHarness(true, linkingAppleInfo()),
		adopter:        &fakeAdopter{},
		events:         &auditSink{},
	}
	f.who = bearerIdentity{userID: uuid.New(), tenantID: f.tenantID}
	f.h.anonymousBearer = func(*http.Request) (bearerIdentity, error) { return f.who, f.bearerErr }
	f.h.anonymousAdopter = f.adopter
	f.h.anonymousAuditSink = f.events
	return f
}

// linkingProvisionAs posts a choice with the given Bearer access token.
func linkingProvisionAs(h *Handler, body any, bearer string) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, socialProvisionPath, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	h.handleSocialProvision(w, req)
	return w
}

func adoptBody(state string) map[string]string {
	return map[string]string{"state": state, "action": "adopt"}
}

func provisionCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var resp struct {
		ErrorCode string `json:"error_code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("answer is not JSON: %v (%s)", err, w.Body.String())
	}
	return resp.ErrorCode
}

// The anonymous user is converted in place - the adopter is asked once, for
// the bearer's user, in the tenant of the pending choice, with the identity
// the provider verified - no account is created, the sign-in continues for
// the anonymous user's id, and the continuation is the one create gives.
func TestSocialProvision_AdoptConvertsTheAnonymousSessionInPlace(t *testing.T) {
	f := newAdoptHarness(t)
	state := f.choicePage(t, true)

	redirect := linkingRedirect(t, linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token"))

	if f.adopter.calls != 1 || f.adopter.user != f.who.userID || f.adopter.tenant != f.tenantID {
		t.Fatalf("adopted %d times for %s in %s, want once for %s in %s",
			f.adopter.calls, f.adopter.user, f.adopter.tenant, f.who.userID, f.tenantID)
	}
	info := f.adopter.info
	if info == nil || info.Provider != "apple" || info.ExternalID != "apple-sub-1" ||
		info.Email != "ada@privaterelay.appleuser.com" || info.Name != "Ada Lovelace" || !info.EmailVerified {
		t.Errorf("the parked identity was not handed over: %+v", info)
	}
	if len(f.created) != 0 {
		t.Errorf("adopt created %d accounts, want none", len(f.created))
	}
	if f.ticketCalls != 1 || f.ticketUser != f.who.userID || f.ticketTenant != f.tenantID {
		t.Errorf("ticket calls %d for %s in %s, want 1 for %s in %s", f.ticketCalls, f.ticketUser, f.ticketTenant, f.who.userID, f.tenantID)
	}

	// What create would answer for the same sign-in: the continuation depends
	// on the parked OAuth parameters and the ticket, nothing else.
	g := newLinkingFormHarness(true, linkingAppleInfo())
	created := linkingRedirect(t, linkingProvision(g.h, map[string]string{"state": g.choicePage(t, true), "action": "create"}))
	if redirect != created {
		t.Errorf("adopt continues to %q, create to %q", redirect, created)
	}

	// Single use, like every choice.
	if _, ok := socialStates.Get(state); ok {
		t.Error("the state survives the adoption")
	}
	if w := linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token"); w.Code != http.StatusBadRequest || provisionCode(t, w) != "invalid_state" {
		t.Errorf("a retried adopt: got %d %s, want 400 invalid_state", w.Code, w.Body.String())
	}

	if actions := f.events.actions(); !slices.Equal(actions, []string{"anonymous.adopted"}) {
		t.Fatalf("audit actions %v, want anonymous.adopted alone", actions)
	}
	ev := f.events.events[0]
	if ev.TenantID != f.tenantID || ev.ActorID != f.who.userID || ev.Result != "success" || ev.Metadata["provider"] != "apple" {
		t.Errorf("audit event = %+v", ev)
	}
}

// A bearer that names an ordinary account - or no live anonymous one - is
// refused the way a wrong password is, and nothing is signed in.
func TestSocialProvision_AdoptRefusesAnAccountThatIsNotAnonymous(t *testing.T) {
	f := newAdoptHarness(t)
	f.adopter.err = ErrAnonymousNotAdoptable
	state := f.choicePage(t, true)

	w := linkingProvisionAs(f.h, adoptBody(state), "someone-elses-access-token")

	if w.Code != http.StatusUnauthorized || provisionCode(t, w) != "invalid_credentials" {
		t.Fatalf("got %d %s, want 401 invalid_credentials", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 || len(f.created) != 0 {
		t.Errorf("no ticket and no account without an anonymous session; tickets %d, accounts %d", f.ticketCalls, len(f.created))
	}
	if len(f.events.events) != 0 {
		t.Errorf("nothing to record: %v", f.events.actions())
	}
	// A 401 is the session's problem, not the sign-in's: the person refreshes
	// the session and posts the choice again.
	if _, ok := socialStates.Get(state); !ok {
		t.Error("the state was consumed by a refused bearer")
	}
	f.adopter.err = nil
	if again := linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token"); again.Code != http.StatusOK {
		t.Errorf("the retry: got %d %s, want 200", again.Code, again.Body.String())
	}
}

// Without a bearer there is no proof at all: 401 before anything is read.
func TestSocialProvision_AdoptNeedsABearer(t *testing.T) {
	f := newAdoptHarness(t)
	f.bearerErr = errors.New("missing authorization header")
	state := f.choicePage(t, true)

	for _, bearer := range []string{"", "anonymous-access-token"} {
		w := linkingProvisionAs(f.h, adoptBody(state), bearer)
		if w.Code != http.StatusUnauthorized || provisionCode(t, w) != "invalid_credentials" {
			t.Errorf("bearer %q: got %d %s, want 401 invalid_credentials", bearer, w.Code, w.Body.String())
		}
	}
	if f.adopter.calls != 0 || f.ticketCalls != 0 {
		t.Errorf("adopter calls %d, tickets %d, want none", f.adopter.calls, f.ticketCalls)
	}
	if _, ok := socialStates.Get(state); !ok {
		t.Error("the state was consumed without a session")
	}
}

// A token of another tenant does not adopt anything, and the store is not
// even asked.
func TestSocialProvision_AdoptRefusesABearerOfAnotherTenant(t *testing.T) {
	f := newAdoptHarness(t)
	f.who.tenantID = uuid.New()
	state := f.choicePage(t, true)

	w := linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token")

	if w.Code != http.StatusUnauthorized || provisionCode(t, w) != "invalid_credentials" {
		t.Fatalf("got %d %s, want 401 invalid_credentials", w.Code, w.Body.String())
	}
	if f.adopter.calls != 0 {
		t.Errorf("adopter calls %d, want none", f.adopter.calls)
	}
}

// The state is checked the way it is for create and bind, whatever the
// bearer says.
func TestSocialProvision_AdoptUnknownStateIsInvalidState(t *testing.T) {
	f := newAdoptHarness(t)

	w := linkingProvisionAs(f.h, adoptBody(uuid.NewString()), "anonymous-access-token")

	if w.Code != http.StatusBadRequest || provisionCode(t, w) != "invalid_state" {
		t.Fatalf("got %d %s, want 400 invalid_state", w.Code, w.Body.String())
	}
	if f.adopter.calls != 0 || f.ticketCalls != 0 {
		t.Errorf("adopter calls %d, tickets %d, want none", f.adopter.calls, f.ticketCalls)
	}
}

// The address belongs to another account: the answer create gives, with no
// ticket, and the choice is over.
func TestSocialProvision_AdoptAddressTaken(t *testing.T) {
	f := newAdoptHarness(t)
	f.adopter.err = service.ErrIdentityConflict
	state := f.choicePage(t, true)

	w := linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token")

	if w.Code != http.StatusConflict || provisionCode(t, w) != "email_taken" {
		t.Fatalf("got %d %s, want 409 email_taken", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 || len(f.created) != 0 || len(f.events.events) != 0 {
		t.Errorf("no ticket, no account, nothing recorded: tickets %d, accounts %d, events %v", f.ticketCalls, len(f.created), f.events.actions())
	}
	if _, ok := socialStates.Get(state); ok {
		t.Error("the state survives a refused choice")
	}
}

// The identity belongs to another live account: the answer bind gives.
func TestSocialProvision_AdoptIdentityAlreadyLinked(t *testing.T) {
	f := newAdoptHarness(t)
	f.adopter.err = ErrIdentityAlreadyLinked
	state := f.choicePage(t, true)

	w := linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token")

	if w.Code != http.StatusConflict || provisionCode(t, w) != "already_linked" {
		t.Fatalf("got %d %s, want 409 already_linked", w.Code, w.Body.String())
	}
	if f.ticketCalls != 0 || len(f.events.events) != 0 {
		t.Errorf("no ticket, nothing recorded: tickets %d, events %v", f.ticketCalls, f.events.actions())
	}
	if _, ok := socialStates.Get(state); ok {
		t.Error("the state survives a refused choice")
	}
}

// Without a database there is nothing to convert: 503, and the state stays.
func TestSocialProvision_AdoptWithoutDatabaseIs503(t *testing.T) {
	f := newAdoptHarness(t)
	f.h.anonymousAdopter = nil
	state := f.choicePage(t, true)

	w := linkingProvisionAs(f.h, adoptBody(state), "anonymous-access-token")

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d %s, want 503", w.Code, w.Body.String())
	}
	if _, ok := socialStates.Get(state); !ok {
		t.Error("the state was consumed without a conversion")
	}
}

// create and bind send no bearer and never look at one: a Bearer header on
// either changes nothing, and neither needs the adopt seams.
func TestSocialProvision_CreateAndBindIgnoreTheBearer(t *testing.T) {
	f := newLinkingFormHarness(true, linkingAppleInfo())
	account := uuid.New()
	f.bindReply = func(_, _, _ string) (uuid.UUID, int, string) { return account, http.StatusOK, "" }
	if f.h.anonymousBearer != nil || f.h.anonymousAdopter != nil {
		t.Fatal("the adopt seams are set on a choice that does not use them")
	}

	state := f.choicePage(t, true)
	redirect := linkingRedirect(t, linkingProvisionAs(f.h, map[string]string{"state": state, "action": "create"}, "garbage"))
	if len(f.created) != 1 || f.ticketCalls != 1 || f.ticketUser == account {
		t.Errorf("create: accounts %d, tickets %d for %s", len(f.created), f.ticketCalls, f.ticketUser)
	}

	state = f.choicePage(t, true)
	redirect = linkingRedirect(t, linkingProvisionAs(f.h, map[string]string{
		"state": state, "action": "bind", "username": "ada", "password": "horse battery staple",
	}, "garbage"))
	if f.ticketCalls != 2 || f.ticketUser != account {
		t.Errorf("bind: tickets %d for %s, want 2 for %s", f.ticketCalls, f.ticketUser, account)
	}
	if !strings.HasPrefix(redirect, "/oauth/authorize?") {
		t.Errorf("bind continues to %q", redirect)
	}
}

// The production resolver reads the Bearer the way the service's other
// handlers do: a token signed by the service's key names its sub and tenant,
// and nothing else does. The token the OAuth service issues for an anonymous
// user carries those claims (and is_anonymous), so it is accepted here.
func TestBearerIdentityOf_ReadsTheAccessToken(t *testing.T) {
	kp := &jtiKeyProvider{priv: jtiRSAKey(t)}
	h := jtiHandler(t, kp, &jtiSessionRepo{}, &jtiRefreshRepo{})
	user, tenantID := uuid.New(), uuid.New()

	as := func(token string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, socialProvisionPath, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	// What the OAuth service mints for an anonymous device user (grant_ticket.go).
	anonymous := jtiSign(t, kp.priv, user.String(), tenantID.String(), uuid.NewString())
	claims := jwt.MapClaims{"sub": user.String(), "tenant_id": tenantID.String(), "is_anonymous": true,
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(time.Hour).Unix()}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(kp.priv)
	if err != nil {
		t.Fatal(err)
	}

	who, err := h.bearerIdentityOf(as(anonymous))
	if err != nil || who.userID != user || who.tenantID != tenantID {
		t.Errorf("anonymous token: %+v %v, want %s in %s", who, err, user, tenantID)
	}
	if who, err = h.bearerIdentityOf(as(signed)); err != nil || who.userID != user || who.tenantID != tenantID {
		t.Errorf("signed token: %+v %v, want %s in %s", who, err, user, tenantID)
	}
	for name, r := range map[string]*http.Request{
		"no header":     httptest.NewRequest(http.MethodPost, socialProvisionPath, nil),
		"not a bearer":  httptest.NewRequest(http.MethodPost, socialProvisionPath, nil),
		"flipped byte":  as(jtiFlipSignature(signed)),
		"unsigned":      as(jtiSign(t, nil, user.String(), tenantID.String(), "j")),
		"expired":       as(expiredToken(t, kp.priv, user, tenantID)),
		"foreign key":   as(jtiSign(t, jtiRSAKey(t), user.String(), tenantID.String(), "j")),
		"bad tenant_id": as(jtiSign(t, kp.priv, user.String(), "not-a-tenant", "j")),
	} {
		if name == "not a bearer" {
			r.Header.Set("Authorization", "Basic abc")
		}
		if who, err := h.bearerIdentityOf(r); err == nil {
			t.Errorf("%s: accepted as %+v", name, who)
		}
	}

	// The seam is what the handler consults first.
	want := bearerIdentity{userID: uuid.New()}
	h.anonymousBearer = func(*http.Request) (bearerIdentity, error) { return want, nil }
	if who, err := h.bearerIdentityOf(httptest.NewRequest(http.MethodPost, socialProvisionPath, nil)); err != nil || who != want {
		t.Errorf("seam: %+v %v", who, err)
	}
}

func expiredToken(t *testing.T, priv *rsa.PrivateKey, user, tenantID uuid.UUID) string {
	t.Helper()
	claims := jwt.MapClaims{"sub": user.String(), "tenant_id": tenantID.String(),
		"iat": time.Now().Add(-2 * time.Hour).Unix(), "exp": time.Now().Add(-time.Hour).Unix()}
	s, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
