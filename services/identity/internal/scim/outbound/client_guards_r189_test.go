package outbound

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// (#385 R189 sa-136/sa-138) disable/delete never checked resp.StatusCode -
// any 401/500 returned (user.ID, nil), logging Status "ok" and resetting the
// breaker while the offboarded employee stayed active downstream; and Execute
// retried permanent 4xx, re-issuing non-idempotent POST /Users.
func TestSCIMStatusError_Retryable(t *testing.T) {
	cases := []struct {
		code int
		want bool
	}{
		{408, true}, {429, true}, {500, true}, {503, true},
		{400, false}, {401, false}, {403, false}, {404, false}, {409, false},
	}
	for _, c := range cases {
		e := &SCIMStatusError{Op: "create", Code: c.code}
		if e.Retryable() != c.want {
			t.Errorf("code %d: retryable=%v, want %v", c.code, e.Retryable(), c.want)
		}
	}
}

// newGuardTestClient wires a Client at an httptest server returning the
// given status for every op.
func newGuardTestClient(t *testing.T, status int, hits *int32) (*Client, *Target) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(hits, 1)
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	// Construct the Client literal directly (same package) so the test
	// transport can reach the httptest loopback server - NewClient hardwires
	// the SSRF-safe dialer which blocks loopback by design (R210).
	c := &Client{
		pool:       nil,
		httpClient: &http.Client{Timeout: 5 * time.Second},
		targets:    make(map[string]*Target),
		breakers:   make(map[string]*circuitBreaker),
	}
	tgt := &Target{ID: "t1", TenantID: "ten", Name: "t", Endpoint: srv.URL, Enabled: true}
	c.AddTarget(tgt)
	return c, tgt
}

func TestExecute_DisableFailure_NotSilentSuccess(t *testing.T) {
	var hits int32
	c, tgt := newGuardTestClient(t, 401, &hits)
	op := OpDisableUser
	entry, err := c.Execute(context.Background(), tgt.Name, op, testUser())
	if err == nil {
		t.Fatalf("disable with 401 must fail, got ok entry: %+v", entry)
	}
	if entry.Status == "ok" {
		t.Fatal("401 disable must not log Status ok (was silent deprovision success)")
	}
}

func TestExecute_Delete404_IdempotentSuccess(t *testing.T) {
	var hits int32
	c, tgt := newGuardTestClient(t, 404, &hits)
	entry, err := c.Execute(context.Background(), tgt.Name, OpDeleteUser, testUser())
	if err != nil || entry.Status == "failed" {
		t.Fatalf("delete 404 is idempotent success per SCIM semantics, got err=%v status=%s", err, entry.Status)
	}
}

func TestExecute_Permanent4xx_NoRetry(t *testing.T) {
	var hits int32
	c, tgt := newGuardTestClient(t, 409, &hits)
	_, err := c.Execute(context.Background(), tgt.Name, OpCreateUser, testUser())
	if err == nil {
		t.Fatal("409 create must fail")
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("permanent 409 must be attempted exactly once (no retry), got %d hits", n)
	}
}

func testUser() GGIDUser {
	return GGIDUser{ID: "u-1", UserName: "alice", Active: true}
}
