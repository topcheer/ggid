package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	ggmw "github.com/ggid/ggid/pkg/middleware"
)

// The auth service records a verified email through the identity service's
// admin endpoint: the request has to carry the tenant, and the admin
// authority it asserts has to rest on the internal signature.
func TestHTTPIdentityClient_MarkEmailVerified(t *testing.T) {
	t.Setenv("GGID_INTERNAL_SECRET", "unit-test-internal-secret")
	tenantID, userID := uuid.New(), uuid.New()

	type seen struct {
		method, path string
		headers      http.Header
		body         map[string]string
	}
	got := make(chan seen, 4)
	var status atomic.Int32
	status.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		got <- seen{method: r.Method, path: r.URL.Path, headers: r.Header.Clone(), body: body}
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	c := NewHTTPIdentityClient(srv.URL)

	if err := c.MarkEmailVerified(context.Background(), tenantID, userID, "Ada@Example.com"); err != nil {
		t.Fatalf("MarkEmailVerified: %v", err)
	}
	req := <-got
	if req.method != http.MethodPost || req.path != "/api/v1/users/"+userID.String()+"/verify-email" {
		t.Fatalf("request %s %s", req.method, req.path)
	}
	if got := req.headers.Get("X-Tenant-ID"); got != tenantID.String() {
		t.Errorf("X-Tenant-ID = %q, want %s", got, tenantID)
	}
	if got := req.headers.Get("X-Scopes"); got != "tenant:admin" {
		t.Errorf("X-Scopes = %q, want tenant:admin", got)
	}
	if req.headers.Get(ggmw.InternalAuthHeaderService) != "auth-service" || req.headers.Get(ggmw.InternalAuthHeaderSignature) == "" {
		t.Error("the asserted admin authority is not covered by an internal signature")
	}
	if req.body["email"] != "Ada@Example.com" {
		t.Errorf("body = %v, want the address that was proven", req.body)
	}

	for _, code := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusInternalServerError} {
		status.Store(int32(code))
		if err := c.MarkEmailVerified(context.Background(), tenantID, userID, "ada@example.com"); err == nil {
			t.Errorf("the identity service answering %d must be an error", code)
		}
		<-got
	}
}
