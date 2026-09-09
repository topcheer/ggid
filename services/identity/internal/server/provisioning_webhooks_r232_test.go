package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#53 batch-3 part-2) provisioning webhooks are persisted now: repo guards,
// tenant context, and validation arms.
func TestProvisioningWebhooks_RequiresTenantContext(t *testing.T) {
	h := &HTTPHandler{provisioningWebhookRepo: newProvisioningWebhookRepo(nil)}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/provisioning-webhooks", nil)
	w := httptest.NewRecorder()
	h.handleProvisioningWebhooks(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no tenant context: got %d want 401", w.Code)
	}
}

func TestProvisioningWebhooks_NoPoolIs503NotFake200(t *testing.T) {
	// (#280 doctrine) a missing store must fail honestly.
	h := &HTTPHandler{provisioningWebhookRepo: newProvisioningWebhookRepo(nil)}
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/provisioning-webhooks", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.handleProvisioningWebhooks(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil pool: got %d want 503", w.Code)
	}
}

func TestProvisioningWebhooks_ValidationArms(t *testing.T) {
	h := &HTTPHandler{provisioningWebhookRepo: newProvisioningWebhookRepo(nil)}
	ctx := ggidtenant.WithContext(context.Background(), &ggidtenant.Context{TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111")})

	cases := []struct {
		name string
		body string
		want int
	}{
		{"ssrf localhost", `{"url":"http://localhost:9090/hook","events":["user.created"]}`, 400},
		{"ssrf private ip", `{"url":"http://10.0.0.5/hook","events":["user.created"]}`, 400},
		{"bad scheme", `{"url":"ftp://example.com/hook"}`, 400},
		// (#53 R256) inet_aton / case bypasses pinned.
		{"ssrf LOCALHOST case", `{"url":"http://LOCALHOST:9090/hook","events":["user.created"]}`, 400},
		{"ssrf MixedCase localhost", `{"url":"http://LocalHost:9090/hook","events":["user.created"]}`, 400},
		{"ssrf decimal ip 127.0.0.1", `{"url":"http://2130706433/hook","events":["user.created"]}`, 400},
		{"ssrf hex ip", `{"url":"http://0x7f000001/hook","events":["user.created"]}`, 400},
		{"ssrf partial quad 127.1", `{"url":"http://127.1/hook","events":["user.created"]}`, 400},
		// Positive control: public dotted-quad passes the SSRF gate (fails
		// later at the nil-pool store as honest 503, proving it got past
		// validation rather than being blanket-rejected).
		{"public dotted quad passes gate", `{"url":"http://93.184.216.34/hook","events":["user.created"]}`, 503},
		{"bad event", `{"url":"https://example.com/hook","events":["user.nope"]}`, 400},
		{"event too long", `{"url":"https://example.com/hook","events":["` + string(make([]byte, 65)) + `"]}`, 400},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/provisioning-webhooks", http.NoBody)
		req.Header.Set("X-Scopes", "tenant:admin") // (#448 R236) mutation gate
		req.Header.Set("Content-Type", "application/json")
		req.Body = io.NopCloser(strings.NewReader(tc.body))
		req = req.WithContext(ctx)
		w := httptest.NewRecorder()
		h.handleProvisioningWebhooks(w, req)
		if w.Code != tc.want {
			t.Fatalf("%s: got %d want %d", tc.name, w.Code, tc.want)
		}
	}
}

func TestProvisioningWebhookRepo_NoPoolGuards(t *testing.T) {
	r := newProvisioningWebhookRepo(nil)
	if err := r.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema nil-pool must be nil: %v", err)
	}
	recs, err := r.List(context.Background(), uuid.Nil)
	if err != nil || len(recs) != 0 {
		t.Fatalf("List nil-pool must return empty,nil: %v %d", err, len(recs))
	}
	if _, err := r.Create(context.Background(), &provisioningWebhookRecord{}); err != nil {
		t.Fatalf("Create nil-pool must be nil: %v", err)
	}
	if ok, err := r.Delete(context.Background(), "x", uuid.Nil); ok || err != nil {
		t.Fatalf("Delete nil-pool must be false,nil: %v %v", ok, err)
	}
}
