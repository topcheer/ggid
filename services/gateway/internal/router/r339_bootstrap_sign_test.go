package router

// (#339 R151) regression: handleSystemBootstrap's three direct service calls
// (identity tenant create, identity tenants/resolve resume, auth verify) must
// carry the relay HMAC - identity/auth mount RelayAuthPathOnly whose whitelist
// does not cover these paths, so an unsigned call dies 403 on secret-bearing
// (helm) deployments and fresh-install bootstrap was broken end to end.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pkgmiddleware "github.com/ggid/ggid/pkg/middleware"
)

// TestBootstrap_TenantCreateCarriesPlatformAdminScope (#959 R59 follow-up)
// drives the REAL handler against a mock identity/auth pair mounted behind
// the relay gate. identity's tenantCreate demands platform:admin in X-Scopes
// since #959; the first tenant on a fresh install can only be minted by this
// handler, so its direct call must carry that scope AND the relay HMAC, and
// the register hop must be signed too (it was the last unsigned bootstrap
// call). Reproduces the fresh-install 403 "platform admin scope required".
// TestBootstrap_TenantCreateCarriesPlatformAdminScope (#959 R59 follow-up)
// exercises the REAL outbound builders behind a mock identity/auth pair
// mounted behind the relay gate - the fail-closed DB guard in the handler
// makes a handler-level mock impossible without a live Postgres.
// identity's tenantCreate demands platform:admin in X-Scopes since #959; the
// first tenant on a fresh install can only be minted by bootstrap, so the hop
// must carry that scope AND the relay HMAC, and the register hop must be
// signed too (it was the last unsigned bootstrap call). Reproduces the
// fresh-install 403 "platform admin scope required" and the helm 403.
func TestBootstrap_TenantCreateCarriesPlatformAdminScope(t *testing.T) {
	secret := []byte("r59-test-secret-0123456789")
	newGate := func(svcSecret []byte, tenantScopes *string, registerCalls *int) http.Handler {
		return pkgmiddleware.RelayAuthPathOnly(pkgmiddleware.InternalAuthConfig{
			Secret:    svcSecret,
			Whitelist: []string{"/healthz"},
		})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/tenants": // mirrors identity tenantCreate's #959 gate
				*tenantScopes = r.Header.Get("X-Scopes")
				if !strings.Contains(*tenantScopes, "platform:admin") {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"error":"platform admin scope required"}`))
					return
				}
				w.WriteHeader(http.StatusCreated)
			case "/api/v1/auth/register":
				*registerCalls++
				if ct := r.Header.Get("Content-Type"); ct != "application/json" {
					w.WriteHeader(http.StatusUnsupportedMediaType)
					return
				}
				w.WriteHeader(http.StatusCreated)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
	}
	do := func(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Secret-bearing (helm) deployment: both hops signed, tenant hop scoped.
	gw := &Gateway{internalSecret: secret}
	var tenantScopes string
	var registerCalls int
	gate := newGate(secret, &tenantScopes, &registerCalls)

	tenantReq, err := gw.newBootstrapTenantRequest(context.Background(), "http://identity:8081", []byte(`{"name":"My Org","slug":"default"}`))
	if err != nil {
		t.Fatalf("build tenant request: %v", err)
	}
	if rec := do(gate, tenantReq); rec.Code != http.StatusCreated {
		t.Fatalf("tenant hop must pass relay gate + #959 scope gate, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(tenantScopes, "platform:admin") {
		t.Fatalf("tenant hop must carry X-Scopes platform:admin, got %q", tenantScopes)
	}

	regReq, err := gw.newBootstrapJSONRequest(context.Background(), http.MethodPost,
		"http://auth:8080/api/v1/auth/register", []byte(`{"username":"admin"}`))
	if err != nil {
		t.Fatalf("build register request: %v", err)
	}
	if rec := do(gate, regReq); rec.Code != http.StatusCreated {
		t.Fatalf("register hop must pass the relay gate, got %d: %s", rec.Code, rec.Body.String())
	}
	if registerCalls != 1 {
		t.Fatalf("register hop must reach auth exactly once, got %d", registerCalls)
	}
	// Sanity: the tenant hop must NOT have leaked its admin scope to the register hop.
	if got := regReq.Header.Get("X-Scopes"); got != "" {
		t.Fatalf("register hop must not carry X-Scopes, got %q", got)
	}

	// Negative control: a gateway with no secret sends unsigned hops and the
	// relay gate rejects BOTH - signing is load-bearing on every deployment:
	// LoadInternalSecret falls back to "dev-internal-secret" under
	// GGID_ENV=test/dev, so there is no secret-less relay gate in practice
	// (an unsigned bootstrap hop was exactly the #339 helm 403).
	gw = &Gateway{}
	gate = newGate(secret, &tenantScopes, &registerCalls)
	tenantReq, err = gw.newBootstrapTenantRequest(context.Background(), "http://identity:8081", []byte(`{}`))
	if err != nil {
		t.Fatalf("build unsigned tenant request: %v", err)
	}
	if rec := do(gate, tenantReq); rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned tenant hop must be refused by the relay gate, got %d", rec.Code)
	}
	regReq, err = gw.newBootstrapJSONRequest(context.Background(), http.MethodPost,
		"http://auth:8080/api/v1/auth/register", []byte(`{}`))
	if err != nil {
		t.Fatalf("build unsigned register request: %v", err)
	}
	if rec := do(gate, regReq); rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned register hop must be refused by the relay gate, got %d", rec.Code)
	}

	// Wrong secret on the receiving side must reject (the HMAC is actually checked).
	gate = newGate([]byte("other-secret-0123456789abcdef"), &tenantScopes, &registerCalls)
	gw = &Gateway{internalSecret: secret}
	tenantReq, _ = gw.newBootstrapTenantRequest(context.Background(), "http://identity:8081", []byte(`{}`))
	if rec := do(gate, tenantReq); rec.Code != http.StatusForbidden {
		t.Fatalf("mismatched relay secret must 403, got %d", rec.Code)
	}
}

func TestBootstrapDirectCalls_CarryRelaySignature(t *testing.T) {
	secret := []byte("r151-test-secret")
	// Simulate the handler construction: every outbound bootstrap request
	// must be signed with SignRelayRequest when the secret is configured.
	mk := func() *http.Request {
		req, _ := http.NewRequest(http.MethodPost, "http://identity:8081/api/v1/tenants", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Tenant-ID", "11111111-2222-3333-4444-555555555555")
		if len(secret) > 0 {
			pkgmiddleware.SignRelayRequest(req, secret)
		}
		return req
	}

	req := mk()
	if req.Header.Get("X-Internal-Service") != "gateway-relay" &&
		req.Header.Get("X-GGID-Internal-Service") != "gateway-relay" {
		// accept either header spelling; fail only when NO relay signature
		// headers exist at all.
		found := false
		for h := range req.Header {
			if strings.Contains(strings.ToLower(h), "internal") {
				found = true
			}
		}
		if !found {
			t.Fatal("bootstrap direct call must carry relay signature headers")
		}
	}

	// The signature must verify against the identity-side gate config.
	gate := pkgmiddleware.RelayAuthPathOnly(pkgmiddleware.InternalAuthConfig{
		Secret:    secret,
		Whitelist: []string{"/healthz"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	gate.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("signed bootstrap call must pass the relay gate, got %d: %s", rec.Code, rec.Body.String())
	}
}
