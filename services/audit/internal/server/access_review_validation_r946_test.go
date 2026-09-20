package httpserver

// (#946 R54) access-review validation nail: the decision leg used to accept
// ANY string - SubmitDecision's SQL folds everything but 'approve' into
// 'revoked' and persists the verbatim input (a typo'd "Approve" silently
// revoked access); the create leg accepted an unbounded roles array straight
// into text[]. Whitelist + bounds mirror the compliance-recipients canon.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r946Req(target, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	return req
}

func TestAccessReviewDecision_Whitelist_R946(t *testing.T) {
	s := &HTTPServer{}

	// Leg 1: every non-canonical decision spelling must 400 - the old
	// contract silently revoked on all of them.
	for _, dec := range []string{"Approve", "APPROVED", "approved", "deny", ""} {
		w := httptest.NewRecorder()
		s.handleAccessReviewDecision(w, r946Req("/api/v1/audit/access-reviews/22222222-2222-2222-2222-222222222222/decision",
			`{"review_id":"22222222-2222-2222-2222-222222222222","decision":"`+dec+`"}`))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("decision %q must 400, got %d", dec, w.Code)
		}
	}

	// Leg 2: canonical decisions pass VALIDATION and reach the repo layer.
	// The handler maps repo errors to 400 "bad request" (pre-existing
	// classification), so the discriminator is the message: the repo path
	// answers "bad request", the whitelist path answers "decision must be".
	for _, dec := range []string{"approve", "revoke"} {
		w := httptest.NewRecorder()
		s.handleAccessReviewDecision(w, r946Req("/api/v1/audit/access-reviews/22222222-2222-2222-2222-222222222222/decision",
			`{"review_id":"22222222-2222-2222-2222-222222222222","decision":"`+dec+`"}`))
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "decision must be") {
			t.Fatalf("canonical decision %q must pass validation (nil pool -> 400 'bad request'), got %d body=%s", dec, w.Code, w.Body.String())
		}
	}
}

func TestAccessReviewCreate_RolesBounds_R946(t *testing.T) {
	s := &HTTPServer{}
	const target = "/api/v1/audit/access-reviews"

	// Leg 3: over 100 role entries -> 400.
	roles := make([]string, 101)
	for i := range roles {
		roles[i] = "r"
	}
	w := httptest.NewRecorder()
	s.handleAccessReviews(w, r946Req(target, `{"user_id":"33333333-3333-3333-3333-333333333333","roles":["`+strings.Join(roles, `","`)+`"]}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("101 roles must 400, got %d", w.Code)
	}

	// Leg 4: single over-length role element -> 400.
	w = httptest.NewRecorder()
	s.handleAccessReviews(w, r946Req(target, `{"user_id":"33333333-3333-3333-3333-333333333333","roles":["`+strings.Repeat("r", 255)+`"]}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("255-char role must 400, got %d", w.Code)
	}

	// Leg 5: bounded roles pass validation to the repo layer (nil pool ->
	// 500 "internal", proving validation passed). (#981 R66) the body now
	// carries a manager_id - manager identity became required in R981.
	w = httptest.NewRecorder()
	s.handleAccessReviews(w, r946Req(target, `{"manager_id":"33333333-3333-3333-3333-333333333333","user_id":"33333333-3333-3333-3333-333333333333","roles":["admin","auditor"]}`))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("bounded roles must pass validation (nil pool -> 500), got %d body=%s", w.Code, w.Body.String())
	}
}
