package httpserver

// (#958 R59) Regression pin: createReviewCampaign had no in-service gate,
// folded garbage reviewer_id into uuid.Nil at the repo layer, and listed
// campaigns with an empty (uuid.Nil) tenant while folding repo errors into
// fabricated empty 200s. Mirrors the identity twin fix (#259/#622).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r958CampServer() *HTTPServer { return NewHTTPServer(nil, nil, nil) }

func r958Req(method, target, body string, scopes, tenant string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	if tenant != "" {
		req.Header.Set("X-Tenant-ID", tenant)
	}
	return req
}

func TestCreateCampaign_AdminGateAndTenantFailClosed(t *testing.T) {
	s := r958CampServer()
	const tid = "11111111-1111-1111-1111-111111111111"
	const rvw = "22222222-2222-2222-2222-222222222222"
	body := `{"scope":"org","reviewer_id":"` + rvw + `"}`

	// 1. No scopes -> 403 (previously created the campaign).
	w := httptest.NewRecorder()
	s.handleReviewCampaigns(w, r958Req(http.MethodPost, "/api/v1/policies/access-reviews/campaigns", body, "", tid))
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope create: got %d, want 403", w.Code)
	}

	// 2. Admin scope but no tenant header -> 403 tenant context required.
	w = httptest.NewRecorder()
	s.handleReviewCampaigns(w, r958Req(http.MethodPost, "/api/v1/policies/access-reviews/campaigns", body, "tenant:admin", ""))
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-tenant create: got %d, want 403", w.Code)
	}

	// 3. Garbage reviewer_id -> 400 (previously reached the repo, which
	// folded it into uuid.Nil and persisted it).
	w = httptest.NewRecorder()
	s.handleReviewCampaigns(w, r958Req(http.MethodPost, "/api/v1/policies/access-reviews/campaigns",
		`{"scope":"org","reviewer_id":"definitely-not-a-uuid"}`, "tenant:admin", tid))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("garbage reviewer_id: got %d, want 400", w.Code)
	}

	// 4. tenant:admin + tenant + canonical reviewer -> 201.
	w = httptest.NewRecorder()
	s.handleReviewCampaigns(w, r958Req(http.MethodPost, "/api/v1/policies/access-reviews/campaigns", body, "tenant:admin", tid))
	if w.Code != http.StatusCreated {
		t.Fatalf("valid create: got %d, want 201 (body: %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), rvw) {
		t.Fatalf("canonical reviewer_id missing from response: %s", w.Body.String())
	}
}

func TestListCampaigns_AdminGateAndTenantBinding(t *testing.T) {
	s := r958CampServer()
	const tid = "11111111-1111-1111-1111-111111111111"
	const path = "/api/v1/policies/access-reviews/campaigns"

	// No scopes -> 403 (previously listed with an empty tenant).
	w := httptest.NewRecorder()
	s.handleReviewCampaigns(w, r958Req(http.MethodGet, path, "", "", tid))
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope list: got %d, want 403", w.Code)
	}

	// Admin scope but no tenant header -> 403.
	w = httptest.NewRecorder()
	s.handleReviewCampaigns(w, r958Req(http.MethodGet, path, "", "platform:admin", ""))
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-tenant list: got %d, want 403", w.Code)
	}

	// Gated + tenant + nil repo -> honest empty 200.
	w = httptest.NewRecorder()
	s.handleReviewCampaigns(w, r958Req(http.MethodGet, path, "", "platform:admin", tid))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "\"count\":0") {
		t.Fatalf("valid list: got %d body %s, want 200 count:0", w.Code, w.Body.String())
	}
}

func TestActiveCampaigns_AdminGate(t *testing.T) {
	s := r958CampServer()
	const tid = "11111111-1111-1111-1111-111111111111"

	w := httptest.NewRecorder()
	s.handleReviewCampaignsActive(w, r958Req(http.MethodGet, "/api/v1/policies/access-reviews/campaigns/active", "", "", tid))
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope active list: got %d, want 403", w.Code)
	}
}

func TestCampaignRepo_ParseFailClosed(t *testing.T) {
	// nil-pool repo: validation must still fire before the dev degradation
	// short-circuit (garbage never degrades to uuid.Nil anywhere).
	repo := NewCampaignRepo(nil)
	if err := repo.Create(nil, &ReviewCampaign{
		ID: "id", TenantID: "11111111-1111-1111-1111-111111111111",
		Scope: "org", ReviewerID: "garbage", Status: "active",
	}); err == nil {
		t.Fatal("Create with garbage reviewer_id: want error, got nil")
	}
	if _, err := repo.ListActive(nil, ""); err == nil {
		t.Fatal("ListActive with empty tenant: want error, got nil")
	}
}
