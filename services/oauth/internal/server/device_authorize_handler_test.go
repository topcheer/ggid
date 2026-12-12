package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/conf"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/repository"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

// The device authorization request is the first call of RFC 8628 and the
// device has no credentials yet. Until r263 every failure of it answered 500
// "internal error", and the only route that carried verification_uri_complete
// built it on a domain the deployment no longer owns, without the tenant the
// hosted page needs.

type deviceAuthorizeClientRepo struct {
	repository.ClientRepository
	clients map[string]*domain.OAuthClient
}

func (r *deviceAuthorizeClientRepo) GetClientByID(_ context.Context, tenantID uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	if c, ok := r.clients[clientID]; ok && c.TenantID == tenantID {
		return c, nil
	}
	return nil, errors.New("client not found")
}

// deviceAuthorizeMux registers the three names the way server.go does.
func deviceAuthorizeMux(tenant uuid.UUID, issuer string) *http.ServeMux {
	mux := http.NewServeMux()
	svc := service.NewOAuthService(&deviceAuthorizeClientRepo{clients: map[string]*domain.OAuthClient{
		"device-app":   {TenantID: tenant, ClientID: "device-app", Enabled: true, Scopes: []string{"openid", "profile"}},
		"disabled-app": {TenantID: tenant, ClientID: "disabled-app", Enabled: false},
	}}, nil, nil, nil, issuer)
	deviceAuthorizeRoutes(mux, svc, func() string { return issuer })
	return mux
}

// Other tests of this package build the router without a config, so
// registering these routes must not read it: it used to, and that took the
// whole package down. Through the real router, with a config, all three names
// answer and advertise the tenant-scoped verification URI.
func TestDeviceAuthorize_ThroughTheRouter(t *testing.T) {
	tenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	svc := service.NewOAuthService(&deviceAuthorizeClientRepo{clients: map[string]*domain.OAuthClient{
		"device-app": {TenantID: tenant, ClientID: "device-app", Enabled: true},
	}}, nil, nil, nil, "test-issuer")
	_ = buildHandler(svc, nil, nil, nil, nil, nil) // no config: must not panic here

	h := buildHandler(svc, &conf.Config{Issuer: "https://test.ggid.dev"}, nil, nil, nil, nil)
	for _, name := range []string{"/api/v1/oauth/device", "/api/v1/oauth/device_authorization", "/api/v1/oauth/device_authorize"} {
		w, body := postDeviceAuthorize(h, name, url.Values{"client_id": {"device-app"}, "tenant_id": {tenant.String()}}, nil)
		if w.Code != http.StatusOK || body["device_code"] == "" {
			t.Errorf("POST %s through the router: HTTP %d, device_code present=%t; want 200 with a device code",
				name, w.Code, body["device_code"] != "")
		}
		if got, want := body["verification_uri"], "https://test.ggid.dev/device?tenant_id="+tenant.String(); got != want {
			t.Errorf("POST %s: verification_uri = %v, want %s", name, got, want)
		}
	}
}

func postDeviceAuthorize(mux http.Handler, path string, form url.Values, headers map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	body := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w, body
}

func TestDeviceAuthorize_ThreeNamesOneResponse(t *testing.T) {
	tenant := uuid.New()
	const issuer = "https://auth.example.com/"
	mux := deviceAuthorizeMux(tenant, issuer)

	for _, name := range []string{"/api/v1/oauth/device", "/api/v1/oauth/device_authorization", "/api/v1/oauth/device_authorize"} {
		w, body := postDeviceAuthorize(mux, name, url.Values{
			"client_id": {"device-app"}, "tenant_id": {tenant.String()}, "scope": {"openid profile"},
		}, map[string]string{"X-Real-IP": "203.0.113.10"})
		if w.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d (%s)", name, w.Code, w.Body.String())
		}
		userCode, _ := body["user_code"].(string)
		deviceCode, _ := body["device_code"].(string)
		if deviceCode == "" || len(userCode) != 9 {
			t.Fatalf("%s: bad codes: device=%q user=%q", name, deviceCode, userCode)
		}
		// The issuer's trailing slash is trimmed, the tenant rides on the
		// URI, and the complete form adds the code.
		wantURI := "https://auth.example.com/device?tenant_id=" + tenant.String()
		if got, _ := body["verification_uri"].(string); got != wantURI {
			t.Errorf("%s: verification_uri = %q, want %q", name, got, wantURI)
		}
		if got, _ := body["verification_uri_complete"].(string); got != wantURI+"&user_code="+userCode {
			t.Errorf("%s: verification_uri_complete = %q, want %q", name, got, wantURI+"&user_code="+userCode)
		}
		if body["expires_in"] != float64(900) || body["interval"] != float64(5) {
			t.Errorf("%s: expires_in=%v interval=%v, want 900 and 5", name, body["expires_in"], body["interval"])
		}
	}
}

// A device must be able to tell its own mistakes from a broken server.
func TestDeviceAuthorize_ErrorsCarryTheirCause(t *testing.T) {
	tenant := uuid.New()
	mux := deviceAuthorizeMux(tenant, "https://auth.example.com")
	form := func(client, ten string) url.Values {
		return url.Values{"client_id": {client}, "tenant_id": {ten}}
	}
	ip := map[string]string{"X-Real-IP": "203.0.113.11"}

	cases := []struct {
		name, client, tenant, wantError string
		wantStatus                      int
	}{
		{"unknown client", "no-such-app", tenant.String(), "invalid_client", http.StatusBadRequest},
		{"disabled client", "disabled-app", tenant.String(), "unauthorized_client", http.StatusBadRequest},
		{"no tenant", "device-app", "", "", http.StatusBadRequest},
		{"tenant is not a UUID", "device-app", "default", "", http.StatusBadRequest},
		{"other tenant's client", "device-app", uuid.NewString(), "invalid_client", http.StatusBadRequest},
	}
	for _, tc := range cases {
		w, body := postDeviceAuthorize(mux, "/api/v1/oauth/device_authorization", form(tc.client, tc.tenant), ip)
		if w.Code != tc.wantStatus {
			t.Errorf("%s: status %d, want %d (%s)", tc.name, w.Code, tc.wantStatus, w.Body.String())
		}
		if tc.wantError != "" && body["error"] != tc.wantError {
			t.Errorf("%s: error = %v, want %q", tc.name, body["error"], tc.wantError)
		}
	}

	w, _ := postDeviceAuthorize(mux, "/api/v1/oauth/device_authorization", url.Values{"tenant_id": {tenant.String()}}, ip)
	if w.Code != http.StatusBadRequest {
		t.Errorf("missing client_id: status %d, want 400", w.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/oauth/device_authorization", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", rec.Code)
	}
}

// The per-address budget is enforced on the address the gateway vouches for.
func TestDeviceAuthorize_ExhaustedAddressAnswers429(t *testing.T) {
	tenant := uuid.New()
	mux := deviceAuthorizeMux(tenant, "https://auth.example.com")
	form := url.Values{"client_id": {"device-app"}, "tenant_id": {tenant.String()}}

	for i := 0; i < service.DeviceAuthPerIPHour; i++ {
		w, _ := postDeviceAuthorize(mux, "/api/v1/oauth/device_authorization", form, map[string]string{"X-Real-IP": "203.0.113.12"})
		if w.Code != http.StatusOK {
			t.Fatalf("request %d must succeed, got %d (%s)", i+1, w.Code, w.Body.String())
		}
	}
	w, body := postDeviceAuthorize(mux, "/api/v1/oauth/device_authorization", form, map[string]string{"X-Real-IP": "203.0.113.12"})
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("request %d must be rate limited, got %d (%s)", service.DeviceAuthPerIPHour+1, w.Code, w.Body.String())
	}
	if body["error"] != "too_many_requests" {
		t.Errorf("error = %v, want too_many_requests", body["error"])
	}
	if w, _ := postDeviceAuthorize(mux, "/api/v1/oauth/device_authorization", form, map[string]string{"X-Real-IP": "203.0.113.13"}); w.Code != http.StatusOK {
		t.Fatalf("another address is not affected, got %d (%s)", w.Code, w.Body.String())
	}
}

func TestClientIP(t *testing.T) {
	cases := []struct{ name, realIP, forwarded, remote, want string }{
		{"gateway-vouched header", "203.0.113.5", "", "10.42.0.250:51000", "203.0.113.5"},
		// The shape of a request that came through the gateway: it sets
		// X-Real-IP, and Go's ReverseProxy then adds X-Forwarded-For with the
		// gateway's own peer, the ingress pod.
		{"the ingress pod in the forwarded chain does not win", "203.0.113.5", "10.42.0.7", "10.42.0.250:51000", "203.0.113.5"},
		{"no header falls back to the peer", "", "", "198.51.100.7:51000", "198.51.100.7"},
		{"a forged non-address falls back to the peer", "not-an-ip", "", "198.51.100.7:51000", "198.51.100.7"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.RemoteAddr = tc.remote
		if tc.realIP != "" {
			req.Header.Set("X-Real-IP", tc.realIP)
		}
		if tc.forwarded != "" {
			req.Header.Set("X-Forwarded-For", tc.forwarded)
		}
		if got := clientIP(req); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
