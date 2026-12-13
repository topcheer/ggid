package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/social"
)

// An account deleted with a proof from Apple's sheet takes the person's Sign
// in with Apple authorization back: the proof's exchange issued a refresh
// token for the very app the person is deleting through. The connector is the
// fake of social_native_test.go, which records what it is asked to revoke.

// grantReadyHarness is a deletion harness whose proof's exchange issued a
// refresh token, and whose owner is established.
func grantReadyHarness(t *testing.T) *deletionProofHarness {
	t.Helper()
	f := newDeletionProofHarness(t, true)
	f.conn.tokens = &social.Tokens{RefreshToken: "rt-of-the-proof"}
	return f
}

func TestAccountDeletion_TakesTheAppleAuthorizationBack(t *testing.T) {
	f := grantReadyHarness(t)

	w := f.delete(t, appleProofBody(), true)
	if a := decodeDeletion(t, w); w.Code != http.StatusOK || !a.Deleted {
		t.Fatalf("status %d answer %s, want 200 deleted", w.Code, w.Body.String())
	}
	if f.conn.revokeCalls != 1 || f.conn.revokedToken != "rt-of-the-proof" || f.conn.revokedClient != nativeAppID {
		t.Errorf("asked to revoke %d times (token %q, client %q), want once with the proof's refresh token for %q",
			f.conn.revokeCalls, f.conn.revokedToken, f.conn.revokedClient, nativeAppID)
	}
	if f.conn.calls != 1 {
		t.Errorf("the code was exchanged %d times, want once", f.conn.calls)
	}
}

// Nothing is taken back while the person is not established as the owner: a
// deletion that did not happen must not cost anyone their Apple authorization.
func TestAccountDeletion_NothingIsRevokedUntilTheOwnerIsEstablished(t *testing.T) {
	f := newDeletionProofHarness(t, false)
	f.conn.tokens = &social.Tokens{RefreshToken: "rt"}
	w := f.delete(t, appleProofBody(), true)
	if a := decodeDeletion(t, w); w.Code != http.StatusUnauthorized || a.ErrorCode != "apple_verification_failed" {
		t.Fatalf("another person's Apple Account: status %d code %q, want 401 apple_verification_failed", w.Code, a.ErrorCode)
	}
	if f.conn.revokeCalls != 0 {
		t.Errorf("asked to revoke %d times for a proof that established nobody, want none", f.conn.revokeCalls)
	}

	// A code Apple refused exchanged nothing.
	f = grantReadyHarness(t)
	f.conn.err = fmt.Errorf("apple token exchange: %w (invalid_grant)", social.ErrCodeRejected)
	w = f.delete(t, appleProofBody(), true)
	if a := decodeDeletion(t, w); w.Code != http.StatusBadRequest || a.ErrorCode != "invalid_code" {
		t.Fatalf("a refused code: status %d code %q, want 400 invalid_code", w.Code, a.ErrorCode)
	}
	if f.conn.revokeCalls != 0 {
		t.Errorf("asked to revoke %d times for a refused code, want none", f.conn.revokeCalls)
	}
}

// The account's own tokens must die first, and that step fails closed: when
// it fails nothing is deleted. Nothing is taken back from Apple either - the
// person's authorization does not go with a deletion that did not happen.
func TestAccountDeletion_NothingIsRevokedWhenTheTokensCouldNotBeKilled(t *testing.T) {
	// Both of the revocation's writes fail, which is what makes it fail closed
	// (TestAccountDeletionReportsAFailedRevocation).
	f := grantReadyHarness(t)
	failing, _ := newDeletionHandler(true, true)
	f.h.revocationMgr = failing.revocationMgr

	w := f.delete(t, appleProofBody(), true)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d answer %s, want 500: nothing is deleted", w.Code, w.Body.String())
	}
	if f.conn.revokeCalls != 0 {
		t.Errorf("asked to revoke %d times for a deletion that did not happen, want none", f.conn.revokeCalls)
	}
}

// waitForRevoke ends when the connector has been asked to revoke n times.
func waitForRevoke(t *testing.T, ch <-chan int, n int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-ch:
			if got >= n {
				return
			}
		case <-deadline:
			t.Fatalf("the connector was not asked %d times in time", n)
		}
	}
}

// Apple refusing, or not answering, never holds the deletion back. A refusal
// is final and asked once; not answering is asked three times - the first
// while the answer waits, the rest by itself. The answer says nothing of it:
// the outcome is in the audit trail.
func TestAccountDeletion_AppleNotAnsweringNeverHoldsTheDeletionBack(t *testing.T) {
	noGrantRetryWait(t)
	f := grantReadyHarness(t)
	f.conn.revokeErr = fmt.Errorf("%w (invalid_client)", social.ErrRevokeRejected)
	w := f.delete(t, appleProofBody(), true)
	if a := decodeDeletion(t, w); w.Code != http.StatusOK || !a.Deleted {
		t.Fatalf("a refusal: status %d answer %s, want 200 deleted", w.Code, w.Body.String())
	}
	if f.conn.revokeCalls != 1 {
		t.Errorf("a refusal: asked to revoke %d times, want once", f.conn.revokeCalls)
	}

	asked := make(chan int, 8)
	f = grantReadyHarness(t)
	f.conn.revokeHook = func(n int) { asked <- n }
	f.conn.revokeErr = errors.New(`apple revoke: Post "https://appleid.apple.com/auth/revoke": dial tcp: i/o timeout`)
	w = f.delete(t, appleProofBody(), true)
	if a := decodeDeletion(t, w); w.Code != http.StatusOK || !a.Deleted {
		t.Fatalf("not answering: status %d answer %s, want 200 deleted", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "dial tcp") {
		t.Errorf("the answer carries Apple's trouble: %s", w.Body.String())
	}
	waitForRevoke(t, asked, 3)
}

// deleteOnContext is the harness's delete, on the caller's context.
func (f *deletionProofHarness) deleteOnContext(ctx context.Context, body map[string]any) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/account/delete", strings.NewReader(string(data))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", f.userID.String())
	req.Header.Set("X-Tenant-ID", f.tenantID.String())
	w := httptest.NewRecorder()
	f.h.handleAccountDeletion(w, req)
	return w
}

// The asking is not the request's. On the first design it was, and a provider
// that did not answer kept the account alive: the gateway gave the request
// up, the cancellation reached the deletion statements, and the account
// stayed with its sessions revoked (seen on the local run). Here the request
// is given up while Apple is being asked, and the deletion is still done.
func TestAccountDeletion_AGivenUpRequestDoesNotCutTheAskingShort(t *testing.T) {
	noGrantRetryWait(t)
	socialGrantAnswerWait, socialGrantAttemptTimeout = 150*time.Millisecond, 40*time.Millisecond
	f := grantReadyHarness(t)
	ended := make(chan error, 8)
	f.conn.revokeEnded = func(_ int, err error) { ended <- err }
	f.conn.revokeHang = true

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		// Whoever is waiting for the answer gives up 50ms in - long before
		// the first ask's own wait is over.
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	w := f.deleteOnContext(ctx, appleProofBody())
	if a := decodeDeletion(t, w); w.Code != http.StatusOK || !a.Deleted {
		t.Fatalf("status %d answer %s, want 200 deleted: the account goes whether or not anyone is still asking", w.Code, w.Body.String())
	}
	// The first ask ended on its own deadline, not on the request's: it was
	// still waiting when the request was given up at 50ms, and ran its 150ms.
	select {
	case err := <-ended:
		if err != context.DeadlineExceeded {
			t.Errorf("the first ask ended with %v, want its own deadline (%v): the request's clock must not govern the asking",
				err, context.DeadlineExceeded)
		}
	default:
		t.Fatal("the first ask had not ended when the answer was written")
	}
	// The two asks that go on by themselves end the same way, each on its own
	// deadline.
	for n := 2; n <= 3; n++ {
		select {
		case err := <-ended:
			if err != context.DeadlineExceeded {
				t.Errorf("ask %d ended with %v, want its own deadline", n, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("ask %d did not end in time", n)
		}
	}
}

// grantRevoker is a connector asked to revoke. errs is what each call
// answers, the last answer repeating; empty means every call succeeds.
type grantRevoker struct {
	errs          []error
	calls         int
	token, client string
}

func (r *grantRevoker) RevokeRefreshToken(_ context.Context, refreshToken, clientID string) error {
	answer := error(nil)
	if n := len(r.errs); n > 0 {
		i := r.calls
		if i >= n {
			i = n - 1
		}
		answer = r.errs[i]
	}
	r.calls++
	r.token, r.client = refreshToken, clientID
	return answer
}

// hangingRevoker never answers until the caller gives up, and says how that
// ended.
type hangingRevoker struct {
	calls  int
	ended  error
	ctxErr func(error)
}

func (r *hangingRevoker) RevokeRefreshToken(ctx context.Context, _, _ string) error {
	r.calls++
	<-ctx.Done()
	r.ended = ctx.Err()
	if r.ctxErr != nil {
		r.ctxErr(ctx.Err())
	}
	return ctx.Err()
}

func grantOf(r social.TokenRevoker) *appleDeletionGrant {
	return &appleDeletionGrant{appID: nativeAppID, revoker: r, tokens: &social.Tokens{RefreshToken: "rt"}}
}

// noGrantRetryWait takes the waiting out of the retries, and restores every
// knob it or its test touches.
func noGrantRetryWait(t *testing.T) {
	t.Helper()
	wait, answer, attempt := socialGrantRetryWaits, socialGrantAnswerWait, socialGrantAttemptTimeout
	socialGrantRetryWaits = []time.Duration{0, 0}
	t.Cleanup(func() {
		socialGrantRetryWaits, socialGrantAnswerWait, socialGrantAttemptTimeout = wait, answer, attempt
	})
}

func TestAskSocialGrant_WhatIsAskedAndWhatIsRecorded(t *testing.T) {
	noGrantRetryWait(t)
	user := uuid.New()
	h := &Handler{}
	cases := map[string]struct {
		errs      []error
		wantCalls int
		want      socialGrantOutcome
	}{
		"taken back at the first ask": {
			wantCalls: 1,
			want:      socialGrantOutcome{record: true, result: "success", client: nativeAppID},
		},
		"not answering, then answering": {
			errs: []error{errors.New("i/o timeout"), nil}, wantCalls: 2,
			want: socialGrantOutcome{record: true, result: "success", client: nativeAppID},
		},
		"never answering": {
			errs: []error{errors.New("i/o timeout")}, wantCalls: 3,
			want: socialGrantOutcome{record: true, result: "failure", reason: socialGrantUnreachable, client: nativeAppID},
		},
		"refused for good is asked once": {
			errs: []error{fmt.Errorf("%w (invalid_client)", social.ErrRevokeRejected)}, wantCalls: 1,
			want: socialGrantOutcome{record: true, result: "failure", reason: socialGrantRefused, client: nativeAppID},
		},
	}
	for name, c := range cases {
		r := &grantRevoker{errs: c.errs}
		got := h.askSocialGrant(context.Background(), user, grantOf(r), nil)
		if got != c.want {
			t.Errorf("%s: outcome %+v, want %+v", name, got, c.want)
		}
		if r.calls != c.wantCalls {
			t.Errorf("%s: asked %d times, want %d", name, r.calls, c.wantCalls)
		}
		if r.token != "rt" || r.client != nativeAppID {
			t.Errorf("%s: asked to revoke token %q for client %q, want the proof's token for %q", name, r.token, r.client, nativeAppID)
		}
	}
	// What an earlier ask answered is where this one carries on: two asks
	// were spent, one is left.
	r := &grantRevoker{errs: []error{errors.New("i/o timeout")}}
	got := h.askSocialGrant(context.Background(), user, grantOf(r), errors.New("i/o timeout"))
	if got.result != "failure" || got.reason != socialGrantUnreachable || r.calls != 2 {
		t.Errorf("carrying on: outcome %+v after %d asks, want a failure by not answering after the two left", got, r.calls)
	}
}

// One ask is bounded: a provider that never answers cannot hold anything for
// as long as its caller lives.
func TestAskSocialGrant_EachAskIsBounded(t *testing.T) {
	noGrantRetryWait(t)
	socialGrantAttemptTimeout = 20 * time.Millisecond
	r := &hangingRevoker{}

	started := time.Now()
	got := (&Handler{}).askSocialGrant(context.Background(), uuid.New(), grantOf(r), nil)
	if got.result != "failure" || got.reason != socialGrantUnreachable || r.calls != 3 {
		t.Fatalf("outcome %+v after %d calls, want a failure by not answering after 3", got, r.calls)
	}
	if waited := time.Since(started); waited > 2*time.Second {
		t.Errorf("three unanswered asks took %s, want well under two seconds", waited)
	}
}

func TestAskSocialGrant_StopsAskingWhenTheCallerIsDone(t *testing.T) {
	wait, answer, attempt := socialGrantRetryWaits, socialGrantAnswerWait, socialGrantAttemptTimeout
	socialGrantRetryWaits = []time.Duration{time.Hour, time.Hour}
	t.Cleanup(func() {
		socialGrantRetryWaits, socialGrantAnswerWait, socialGrantAttemptTimeout = wait, answer, attempt
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	r := &grantRevoker{errs: []error{errors.New("i/o timeout")}}

	got := (&Handler{}).askSocialGrant(ctx, uuid.New(), grantOf(r), nil)
	if got.result != "failure" || got.reason != socialGrantUnreachable || r.calls != 1 {
		t.Errorf("outcome %+v after %d calls, want a failure by not answering after one: a caller that is done asks no more", got, r.calls)
	}
}

// What is settled while the answer waits is settled at once; what is not goes
// on by itself, and the returned function ends when it is recorded.
func TestRevokeSocialGrantAfterDeletion_WhatWaitsForTheAnswer(t *testing.T) {
	noGrantRetryWait(t)
	user, tenant := uuid.New(), uuid.New()
	h := &Handler{}

	// A refusal is final: one ask, settled now.
	r := &grantRevoker{errs: []error{fmt.Errorf("%w (invalid_client)", social.ErrRevokeRejected)}}
	if settled := h.revokeSocialGrantAfterDeletion(context.Background(), &socialGrantPending{userUUID: user, tenantUUID: tenant, grant: grantOf(r)}); settled == nil {
		t.Fatal("no function to wait on")
	} else if r.calls != 1 {
		t.Errorf("a refusal: asked %d times, want once", r.calls)
	}

	// Apple slow: the first ask is cut at the answer's wait, the next one
	// takes the authorization back, and that is not the answer's to wait for.
	socialGrantAnswerWait = 60 * time.Millisecond
	socialGrantAttemptTimeout = time.Second
	first := make(chan error, 1)
	r = &grantRevoker{}
	slow := &firstSlowRevoker{slow: &hangingRevoker{ctxErr: func(err error) { first <- err }}, then: r}
	settled := h.revokeSocialGrantAfterDeletion(context.Background(), &socialGrantPending{userUUID: user, tenantUUID: tenant, grant: grantOf(slow)})
	waitDeadline := time.After(5 * time.Second)
	select {
	case err := <-first:
		if err != context.DeadlineExceeded {
			t.Errorf("the first ask ended with %v, want the answer's own wait (%v)", err, context.DeadlineExceeded)
		}
	case <-waitDeadline:
		t.Fatal("the first ask was not cut at the answer's wait")
	}
	settled()
	if r.calls != 1 || slow.slow.calls != 1 {
		t.Errorf("asks: first %d, then %d, want one each", slow.slow.calls, r.calls)
	}

	// A deletion proven with a password alone has nothing to ask with, and
	// that is settled at once.
	r = &grantRevoker{}
	settled = h.revokeSocialGrantAfterDeletion(context.Background(), &socialGrantPending{userUUID: user, tenantUUID: tenant, standing: true})
	settled()
	if r.calls != 0 {
		t.Errorf("asked %d times with nothing to ask with, want none", r.calls)
	}
	// Proven with Apple, but the exchange gave no refresh token: the same.
	r = &grantRevoker{}
	settled = h.revokeSocialGrantAfterDeletion(context.Background(),
		&socialGrantPending{userUUID: user, tenantUUID: tenant, grant: &appleDeletionGrant{appID: nativeAppID}})
	settled()
	if r.calls != 0 {
		t.Errorf("asked %d times without a refresh token, want none", r.calls)
	}
}

// firstSlowRevoker does not answer its first call, then answers as then does.
type firstSlowRevoker struct {
	slow *hangingRevoker
	then social.TokenRevoker
	n    int
}

func (r *firstSlowRevoker) RevokeRefreshToken(ctx context.Context, refreshToken, clientID string) error {
	r.n++
	if r.n == 1 {
		return r.slow.RevokeRefreshToken(ctx, refreshToken, clientID)
	}
	return r.then.RevokeRefreshToken(ctx, refreshToken, clientID)
}

// What the deletion still has to do is read before the deletion statements:
// nothing when no Apple code was sent and the account has no Apple identity
// (here there is no database to ask, so there is none).
func TestSocialGrantPendingOf_NothingToDo(t *testing.T) {
	user, tenant := uuid.New(), uuid.New()
	h := &Handler{}
	if p := h.socialGrantPendingOf(context.Background(), user, tenant, nil); p != nil {
		t.Errorf("pending = %+v without an Apple code and without an Apple identity, want none", p)
	}
	// With an Apple code, the proof's grant is what is carried, whatever it holds.
	for name, g := range map[string]*appleDeletionGrant{
		"ready":    grantOf(&grantRevoker{}),
		"no token": {appID: nativeAppID},
	} {
		if p := h.socialGrantPendingOf(context.Background(), user, tenant, g); p == nil || p.grant != g || p.standing {
			t.Errorf("%s: pending = %+v, want the proof's grant carried", name, p)
		}
	}
}

// Every outcome the step can produce is written as the database can store it
// (event_result is success, failure or denied - nothing else is taken), names
// no one and no address, and says why an authorization still stands.
func TestSocialGrantEvent_IsOneTheDatabaseTakes(t *testing.T) {
	noGrantRetryWait(t)
	socialGrantAttemptTimeout = 20 * time.Millisecond
	user, tenant := uuid.New(), uuid.New()
	h := &Handler{}
	byName := map[string]func() socialGrantOutcome{
		"taken back": func() socialGrantOutcome {
			return h.askSocialGrant(context.Background(), user, grantOf(&grantRevoker{}), nil)
		},
		"refused": func() socialGrantOutcome {
			return h.askSocialGrant(context.Background(), user,
				grantOf(&grantRevoker{errs: []error{fmt.Errorf("%w (invalid_client)", social.ErrRevokeRejected)}}), nil)
		},
		"not answering": func() socialGrantOutcome {
			return h.askSocialGrant(context.Background(), user, grantOf(&hangingRevoker{}), nil)
		},
	}
	seen := map[string]bool{}
	for _, name := range []string{"taken back", "refused", "not answering"} {
		got := byName[name]()
		if !got.record {
			t.Errorf("%s: not recorded, want it in the audit trail", name)
			continue
		}
		seen[got.result+"/"+got.reason] = true
		checkSocialGrantEvent(t, name, got, user, tenant)
	}
	for _, want := range []string{"success/", "failure/" + socialGrantRefused, "failure/" + socialGrantUnreachable} {
		if !seen[want] {
			t.Errorf("no outcome recorded as %q: %v", want, seen)
		}
	}
	// What the step settles without asking is one the database takes too.
	for name, o := range map[string]socialGrantOutcome{
		"no code":  {record: true, result: "failure", reason: socialGrantNoCode},
		"no token": {record: true, result: "failure", reason: socialGrantNoToken, client: nativeAppID},
	} {
		checkSocialGrantEvent(t, name, o, user, tenant)
	}
}

func checkSocialGrantEvent(t *testing.T, name string, got socialGrantOutcome, user, tenant uuid.UUID) {
	t.Helper()
	switch got.result {
	case "success", "failure", "denied":
	default:
		t.Errorf("%s: result %q is not one the database takes (success, failure, denied)", name, got.result)
	}
	event := socialGrantEvent(got, user, tenant)
	if event.Action != socialGrantAction || event.Result != got.result || event.TenantID != tenant || event.ActorID != user {
		t.Errorf("%s: event = action %q result %q tenant %s actor %s", name, event.Action, event.Result, event.TenantID, event.ActorID)
	}
	// The account is being erased: the event does not keep its name, and
	// has no need of an address.
	if event.ActorName != "" || event.IPAddress != "" || event.UserAgent != "" || event.RequestID != "" {
		t.Errorf("%s: the event carries a name or an address: %+v", name, event)
	}
	if event.Metadata["provider"] != "apple" {
		t.Errorf("%s: metadata = %v, want the provider", name, event.Metadata)
	}
	if got.client != "" && event.Metadata["client"] != got.client {
		t.Errorf("%s: metadata = %v, want the Apple client %q", name, event.Metadata, got.client)
	}
	if got.result == "success" && event.Metadata["reason"] != nil {
		t.Errorf("%s: a success gives a reason: %v", name, event.Metadata)
	}
	if got.result == "failure" && event.Metadata["reason"] == nil {
		t.Errorf("%s: a failure does not say why: %v", name, event.Metadata)
	}
}

// The proof asks the connector for two optional abilities: the tokens of the
// exchange, and revoking. The connector the service builds for Apple - with
// the team's key, as production has it, and with a pre-signed secret - has
// both. A connector wrapped in something that does not forward them would
// never take an authorization back, and say so only as a missing token.
func TestSocialConnectorFactory_AppleHandsOutTokensAndRevokes(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the team's key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal the team's key: %v", err)
	}
	teamKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	for name, cfg := range map[string]*socialLoginConfig{
		"the team's key, as production": {ClientID: "dev.ggid.auth.apple", TeamID: "EGZFS7M525", KeyID: "D57NDZXMMB", PrivateKey: teamKey},
		"a pre-signed client secret":    {ClientID: "dev.ggid.auth.apple", ClientSecret: "pre-signed-secret"},
	} {
		conn, err := createSocialConnector("apple", cfg)
		if err != nil {
			t.Fatalf("%s: createSocialConnector: %v", name, err)
		}
		if _, ok := conn.(social.NativeCodeTokens); !ok {
			t.Errorf("%s: the connector hands out no tokens (%T)", name, conn)
		}
		revoker, ok := conn.(social.TokenRevoker)
		if !ok {
			t.Errorf("%s: the connector cannot revoke (%T)", name, conn)
			continue
		}
		grant := &appleDeletionGrant{appID: nativeAppID, revoker: revoker, tokens: &social.Tokens{RefreshToken: "rt"}}
		if !grant.canRevoke() {
			t.Errorf("%s: a proof through this connector could not revoke", name)
		}
	}
}

// The connector's two abilities are optional: one that hands out no tokens,
// or cannot revoke, is still a native sign-in connector.
func TestAppleDeletionGrant_NeedsBothToRevoke(t *testing.T) {
	tokens := &social.Tokens{RefreshToken: "rt"}
	var missing *appleDeletionGrant
	if missing.canRevoke() {
		t.Error("a nil grant can revoke")
	}
	for name, g := range map[string]*appleDeletionGrant{
		"nothing":                {},
		"tokens alone":           {tokens: tokens},
		"a revoker alone":        {revoker: &grantRevoker{}},
		"an empty refresh token": {revoker: &grantRevoker{}, tokens: &social.Tokens{}},
	} {
		if g.canRevoke() {
			t.Errorf("%s: canRevoke = true, want false", name)
		}
	}
	if !grantOf(&grantRevoker{}).canRevoke() {
		t.Error("a revoker and a refresh token cannot revoke")
	}
}
