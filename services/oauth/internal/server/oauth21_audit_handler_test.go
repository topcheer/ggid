package server

import (
	"bytes"
	"context"
	"crypto"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	ggidcrypto "github.com/ggid/ggid/pkg/crypto"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

type testClientRepo struct {
	clients []*domain.OAuthClient
	// totalOverride (#532 R311): non-zero = report this total from
	// ListClients instead of len(clients) (truncation signal tests).
	totalOverride int
}

func (m *testClientRepo) CreateClient(_ context.Context, _ *domain.OAuthClient) error { return nil }
func (m *testClientRepo) UpdateClientSecret(_ context.Context, _ uuid.UUID, clientID, expectedOldHash, newHash string) error {
	for _, c := range m.clients {
		if c.ClientID == clientID {
			c.ClientSecretHash = newHash
			return nil
		}
	}
	return nil
}
func (m *testClientRepo) GetClientByID(_ context.Context, _ uuid.UUID, clientID string) (*domain.OAuthClient, error) {
	for _, c := range m.clients {
		if c.ClientID == clientID {
			return c, nil
		}
	}
	return nil, nil
}
func (m *testClientRepo) ListClients(_ context.Context, _ uuid.UUID, _, _ int) ([]*domain.OAuthClient, int, error) {
	// totalOverride (#532 R311): when set, report a total larger than the
	// returned page - mirrors the >1000-client truncation the audit must signal.
	if m.totalOverride != 0 {
		return m.clients, m.totalOverride, nil
	}
	return m.clients, len(m.clients), nil
}
func (m *testClientRepo) UpdateClient(_ context.Context, _ uuid.UUID, _ string, client *domain.OAuthClient) (*domain.OAuthClient, error) {
	for i, c := range m.clients {
		if c.ClientID == client.ClientID {
			m.clients[i] = client
			return client, nil
		}
	}
	return nil, nil
}
func (m *testClientRepo) DeleteClient(_ context.Context, _ uuid.UUID, _ string) error { return nil }

type testCodeRepo struct{}

func (m *testCodeRepo) CreateCode(_ context.Context, _ *domain.AuthorizationCode) error { return nil }
func (m *testCodeRepo) ConsumeCode(_ context.Context, _ string) (*domain.AuthorizationCode, error) {
	return nil, nil
}
func (m *testCodeRepo) ResolveTenantFromCode(_ context.Context, _ string) (uuid.UUID, error) {
	return uuid.Nil, nil
}

type testTokenRepo struct{}

func (m *testTokenRepo) RecordIDToken(_ context.Context, _ *domain.IDTokenRecord) error { return nil }
func (m *testTokenRepo) StoreRefreshToken(_ context.Context, _ *domain.RefreshTokenRecord) error {
	return nil
}
func (m *testTokenRepo) GetRefreshToken(_ context.Context, _ uuid.UUID, _ string) (*domain.RefreshTokenRecord, error) {
	return nil, nil
}
func (m *testTokenRepo) RevokeRefreshToken(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}
func (m *testTokenRepo) ConsumeRefreshToken(_ context.Context, _ uuid.UUID, _ string) (bool, error) {
	return true, nil
}
func (m *testTokenRepo) RevokeAllRefreshTokens(_ context.Context, _, _ uuid.UUID) error { return nil }

func (m *testTokenRepo) RevokeRefreshTokensByUserClient(_ context.Context, _, _, _ uuid.UUID) error {
	return nil
}

type testKeyProvider struct{}

func (testKeyProvider) Metadata() ggidcrypto.KeyMetadata { return ggidcrypto.KeyMetadata{} }
func (testKeyProvider) Public() crypto.PublicKey         { return nil }
func (testKeyProvider) Signer() crypto.Signer            { return nil }
func (testKeyProvider) Close() error                     { return nil }

func newTestOAuthService(clients []*domain.OAuthClient) *service.OAuthService {
	return service.NewOAuthService(
		&testClientRepo{clients: clients},
		&testCodeRepo{},
		&testTokenRepo{},
		testKeyProvider{},
		"https://test.example.com",
	)
}

func newTestRequest(method, path string, body []byte) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	// (#864 R65) the audit handler is admin-gated now; these tests exercise
	// the audit logic, not the gate, so inject the gateway-verified scope.
	req.Header.Set("X-Scopes", "tenant:admin")
	tc := &tenant.Context{TenantID: uuid.MustParse("00000000-0000-0000-0000-000000000001")}
	req = req.Clone(tenant.WithContext(req.Context(), tc))
	return req
}

func TestAuditClient_Compliant(t *testing.T) {
	c := &domain.OAuthClient{
		ClientID:                "c-compliant",
		Name:                    "Compliant App",
		Type:                    domain.ClientTypeConfidential,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		RedirectURIs:            []string{"https://app.example.com/callback"},
		TokenEndpointAuthMethod: "client_secret_basic",
		RequirePKCE:             true,
	}
	issues := auditClient(c)
	if len(issues) != 0 {
		t.Fatalf("expected compliant client, got issues: %v", issues)
	}
}

func TestAuditClient_NonCompliant(t *testing.T) {
	c := &domain.OAuthClient{
		ClientID:                "c-bad",
		Name:                    "Legacy App",
		Type:                    domain.ClientTypePublic,
		GrantTypes:              []string{"implicit", "password", "authorization_code"},
		RedirectURIs:            []string{"http://app.example.com/callback", "https://app.example.com/*"},
		TokenEndpointAuthMethod: "none",
		RequirePKCE:             false,
	}
	issues := auditClient(c)
	expected := map[string]bool{
		"implicit_grant_enabled":             true,
		"password_grant_enabled":             true,
		"non_https_redirect_uri":             true,
		"wildcard_redirect_uri":              true,
		"public_client_without_pkce":         true,
		"invalid_token_endpoint_auth_method": true,
	}
	if len(issues) != len(expected) {
		t.Fatalf("expected %d issues, got %d: %v", len(expected), len(issues), issues)
	}
	for _, issue := range issues {
		if !expected[issue] {
			t.Fatalf("unexpected issue: %s", issue)
		}
	}
}

func TestHandleOAuth21Audit_Compliant(t *testing.T) {
	clients := []*domain.OAuthClient{
		{
			ClientID:                "c-001",
			Name:                    "Good App",
			Type:                    domain.ClientTypeConfidential,
			GrantTypes:              []string{"authorization_code"},
			RedirectURIs:            []string{"https://app.example.com/callback"},
			TokenEndpointAuthMethod: "client_secret_basic",
			RequirePKCE:             true,
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/oauth/stats/oauth-2-1-audit", handleOAuth21Audit(newTestOAuthService(clients)))

	req := newTestRequest(http.MethodGet, "/api/v1/oauth/stats/oauth-2-1-audit", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var result OAuth21AuditResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if result.TotalClientsAudited != 1 {
		t.Fatalf("expected 1 client audited, got %d", result.TotalClientsAudited)
	}
	if result.OverallCompliancePct != 100.0 {
		t.Fatalf("expected 100%% compliance, got %f", result.OverallCompliancePct)
	}
	if len(result.NonCompliantClients) != 0 {
		t.Fatalf("expected 0 non-compliant clients, got %d", len(result.NonCompliantClients))
	}
}

func TestHandleOAuth21Audit_NonCompliant(t *testing.T) {
	clients := []*domain.OAuthClient{
		{
			ClientID:                "c-002",
			Name:                    "Legacy App",
			Type:                    domain.ClientTypePublic,
			GrantTypes:              []string{"password"},
			RedirectURIs:            []string{"http://legacy.example.com/callback"},
			TokenEndpointAuthMethod: "none",
			RequirePKCE:             false,
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/oauth/stats/oauth-2-1-audit", handleOAuth21Audit(newTestOAuthService(clients)))

	req := newTestRequest(http.MethodGet, "/api/v1/oauth/stats/oauth-2-1-audit", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var result OAuth21AuditResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if result.TotalClientsAudited != 1 {
		t.Fatalf("expected 1 client audited, got %d", result.TotalClientsAudited)
	}
	if result.OverallCompliancePct != 0.0 {
		t.Fatalf("expected 0%% compliance, got %f", result.OverallCompliancePct)
	}
	if len(result.NonCompliantClients) != 1 {
		t.Fatalf("expected 1 non-compliant client, got %d", len(result.NonCompliantClients))
	}

	nc := result.NonCompliantClients[0]
	if nc.ClientID != "c-002" {
		t.Fatalf("expected client c-002, got %s", nc.ClientID)
	}
	requiredIssues := map[string]bool{
		"password_grant_enabled":             true,
		"non_https_redirect_uri":             true,
		"public_client_without_pkce":         true,
		"invalid_token_endpoint_auth_method": true,
	}
	for issue := range requiredIssues {
		found := false
		for _, got := range nc.Issues {
			if got == issue {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected issue %s, got issues %v", issue, nc.Issues)
		}
	}
}

func TestHandleOAuth21Audit_MethodNotAllowed(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/oauth/stats/oauth-2-1-audit", handleOAuth21Audit(newTestOAuthService(nil)))

	req := newTestRequest(http.MethodPost, "/api/v1/oauth/stats/oauth-2-1-audit", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestHandleOAuth21Audit_MixedCompliance(t *testing.T) {
	clients := []*domain.OAuthClient{
		{
			ClientID:                "c-good",
			Name:                    "Good App",
			Type:                    domain.ClientTypeConfidential,
			GrantTypes:              []string{"authorization_code"},
			RedirectURIs:            []string{"https://good.example.com/callback"},
			TokenEndpointAuthMethod: "client_secret_basic",
			RequirePKCE:             true,
		},
		{
			ClientID:                "c-bad",
			Name:                    "Bad App",
			Type:                    domain.ClientTypePublic,
			GrantTypes:              []string{"authorization_code", "implicit"},
			RedirectURIs:            []string{"https://bad.example.com/callback"},
			TokenEndpointAuthMethod: "client_secret_post",
			RequirePKCE:             false,
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/oauth/stats/oauth-2-1-audit", handleOAuth21Audit(newTestOAuthService(clients)))

	req := newTestRequest(http.MethodGet, "/api/v1/oauth/stats/oauth-2-1-audit", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var result OAuth21AuditResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if result.TotalClientsAudited != 2 {
		t.Fatalf("expected 2 clients audited, got %d", result.TotalClientsAudited)
	}
	if result.OverallCompliancePct != 50.0 {
		t.Fatalf("expected 50%% compliance, got %f", result.OverallCompliancePct)
	}
	if len(result.NonCompliantClients) != 1 {
		t.Fatalf("expected 1 non-compliant client, got %d", len(result.NonCompliantClients))
	}
	if result.NonCompliantClients[0].ClientID != "c-bad" {
		t.Fatalf("expected c-bad non-compliant, got %s", result.NonCompliantClients[0].ClientID)
	}
}

// (#532 R311) the ListClients total was discarded: with more clients than
// the audit page the report must carry truncated:true instead of a silent
// green picture; exact-page reads stay truncated:false.
func TestHandleOAuth21Audit_TruncationSignal_R311(t *testing.T) {
	clients := []*domain.OAuthClient{{
		ClientID: "c-trunc", Name: "Trunc App", Type: domain.ClientTypeConfidential,
		GrantTypes:              []string{"authorization_code"},
		RedirectURIs:            []string{"https://t.example.com/cb"},
		TokenEndpointAuthMethod: "client_secret_basic", RequirePKCE: true,
	}}
	svc := newTestOAuthService(clients)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/oauth/stats/oauth-2-1-audit", handleOAuth21Audit(svc))
	get := func() OAuth21AuditResult {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, newTestRequest(http.MethodGet, "/api/v1/oauth/stats/oauth-2-1-audit", nil))
		var res OAuth21AuditResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		return res
	}
	// Exact page: no truncation.
	if res := get(); res.Truncated {
		t.Fatalf("exact-page audit must not be truncated (#532 R311)")
	}
	// Rebuild the service with a repo reporting 1500 total over a
	// 1-client page -> truncated:true.
	mux2 := http.NewServeMux()
	mux2.HandleFunc("/api/v1/oauth/stats/oauth-2-1-audit", handleOAuth21Audit(service.NewOAuthService(
		&testClientRepo{clients: clients, totalOverride: 1500},
		&testCodeRepo{}, &testTokenRepo{}, testKeyProvider{},
		"https://test.example.com",
	)))
	rec := httptest.NewRecorder()
	mux2.ServeHTTP(rec, newTestRequest(http.MethodGet, "/api/v1/oauth/stats/oauth-2-1-audit", nil))
	var res2 OAuth21AuditResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res2); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if !res2.Truncated {
		t.Fatalf("1500-over-1 audit must signal truncated:true (#532 R311)")
	}
}
