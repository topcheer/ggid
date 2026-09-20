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

func TestCampaignResults_AdminGateTenantAndPathAuthority(t *testing.T) {
	const cid = "33333333-3333-3333-3333-333333333333"
	const path = "/api/v1/policies/access-reviews/campaigns/" + cid + "/results"
	const tid = "11111111-1111-1111-1111-111111111111"

	// 1. No scopes -> 403 (previously wrote/read cross-tenant unchecked).
	s := &HTTPServer{policyMap: NewPolicyMapRepo(nil)}
	w := httptest.NewRecorder()
	s.handleCampaignResults(w, r958Req(http.MethodPost, path, `{"user_id":"u","role_id":"r","decision":"keep"}`, "", tid), cid)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope results POST: got %d, want 403", w.Code)
	}
	w = httptest.NewRecorder()
	s.handleCampaignResults(w, r958Req(http.MethodGet, path, "", "", tid), cid)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope results GET: got %d, want 403", w.Code)
	}

	// 2. Admin scope but no tenant header -> 403.
	w = httptest.NewRecorder()
	s.handleCampaignResults(w, r958Req(http.MethodPost, path, `{"user_id":"u"}`, "tenant:admin", ""), cid)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-tenant results POST: got %d, want 403", w.Code)
	}

	// 3. Gated POST reaches the (unavailable) store -> honest 503, proving
	// gate order and the store path are intact.
	w = httptest.NewRecorder()
	s.handleCampaignResults(w, r958Req(http.MethodPost, path, `{"user_id":"u","role_id":"r","decision":"keep"}`, "tenant:admin", tid), cid)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("gated results POST: got %d, want 503 (store unavailable)", w.Code)
	}

	// 4. Gated GET with nil-pool store -> honest empty 200.
	w = httptest.NewRecorder()
	s.handleCampaignResults(w, r958Req(http.MethodGet, path, "", "tenant:admin", tid), cid)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "\"count\":0") {
		t.Fatalf("gated results GET: got %d body %s, want 200 count:0", w.Code, w.Body.String())
	}

	// 5. Path campaign_id is authoritative: nil policyMap (store skipped)
	// echoes the PATH id even when the body supplies a different one.
	s2 := &HTTPServer{}
	w = httptest.NewRecorder()
	s2.handleCampaignResults(w, r958Req(http.MethodPost, path,
		`{"campaign_id":"body-supplied-id","user_id":"u","decision":"keep"}`, "tenant:admin", tid), cid)
	if w.Code != http.StatusCreated {
		t.Fatalf("path-authority POST: got %d, want 201", w.Code)
	}
	if !strings.Contains(w.Body.String(), cid) || strings.Contains(w.Body.String(), "body-supplied-id") {
		t.Fatalf("body campaign_id leaked into store/response: %s", w.Body.String())
	}
}

func TestCampaignRecommendations_AdminGate(t *testing.T) {
	s := &HTTPServer{}
	const cid = "33333333-3333-3333-3333-333333333333"

	// No scopes -> 403 (previously returned recommendations to anyone).
	w := httptest.NewRecorder()
	s.handleCampaignRecommendations(w, r958Req(http.MethodGet,
		"/api/v1/policies/access-reviews/campaigns/"+cid+"/recommendations", "", "", ""), cid)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-scope recommendations: got %d, want 403", w.Code)
	}

	// Gated request proceeds to campaign_id validation (garbage -> 400).
	w = httptest.NewRecorder()
	s.handleCampaignRecommendations(w, r958Req(http.MethodGet,
		"/api/v1/policies/access-reviews/campaigns/not-a-uuid/recommendations", "", "tenant:admin", ""), "not-a-uuid")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("gated garbage campaign_id: got %d, want 400", w.Code)
	}
}
