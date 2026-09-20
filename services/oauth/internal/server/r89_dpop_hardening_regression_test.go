package server

// (#225 R89) regressions for the DPoP handler hardening:
// - binding reads must surface infra errors (verify answers 503, bind
//   refuses) instead of treating an outage as is_bound:false;
// - proof jtis are single-use within the freshness window.

import (
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// errMapRepo fails every Get - simulates a PG outage on the binding store.
type errMapRepo struct{}

func (e *errMapRepo) Get(context.Context, string, string) (map[string]any, error) {
	return nil, stderrors.New("pg down")
}
func (e *errMapRepo) Store(context.Context, string, string, map[string]any) error {
	return nil
}
func (e *errMapRepo) List(context.Context, string, int) ([]map[string]any, error) {
	return nil, stderrors.New("pg down")
}
func (e *errMapRepo) ListByKey(context.Context, string, string, string, int) ([]map[string]any, error) {
	return nil, stderrors.New("pg down")
}
func (e *errMapRepo) Delete(context.Context, string, string) error {
	return nil
}
func (e *errMapRepo) EnsureSchema(context.Context) error { return nil }

func TestDPoPBindingRead_ErrorSurfaces_NotFalse(t *testing.T) {
	orig := mapRepoVar
	mapRepoVar = &errMapRepo{}
	defer func() { mapRepoVar = orig }()
	dpopCache.Delete("tok-err-1")

	if jkt := CheckTokenDPoPBinding(context.Background(), "tok-err-1"); jkt != "" {
		t.Fatalf("compat wrapper must still map error to empty, got %q", jkt)
	}
	if _, err := checkTokenDPoPBindingE(context.Background(), "tok-err-1"); err == nil {
		t.Fatal("#225: checkTokenDPoPBindingE must surface the infra error")
	}
	// Write-once guard must refuse (not best-effort) while the store is down.
	if TryBindTokenToDPoP(context.Background(), "tok-err-1", "jkt-a") {
		t.Fatal("#225: TryBindTokenToDPoP must refuse to bind on a read error")
	}
}

func TestDPoPVerifyHandler_StoreOutage503(t *testing.T) {
	orig := mapRepoVar
	mapRepoVar = &errMapRepo{}
	defer func() { mapRepoVar = orig }()
	dpopCache.Delete("tok-err-2")

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/oauth/token/dpop-verify",
		strings.NewReader(`{"access_token":"tok-err-2"}`))
	handleDPoPTokenVerify(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("#225: store outage must answer 503, got %d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"valid":true`) {
		t.Fatal("#225: outage response must not claim valid:true")
	}
}

func TestDPoPJTI_SingleUse(t *testing.T) {
	dpopJTISeen.Store("jti-once", time.Now().Add(4*time.Minute)) // still within window
	if dpopJTIOnce("jti-once") {
		t.Fatal("#225: duplicate jti within the window must be rejected")
	}
	dpopJTISeen.Store("jti-expired", time.Now().Add(-2*dpopJTIWindow)) // outside window
	if !dpopJTIOnce("jti-expired") {
		t.Fatal("#225: jti outside the freshness window must be accepted again")
	}
	dpopJTISeen.Delete("jti-once")
	dpopJTISeen.Delete("jti-expired")
}
