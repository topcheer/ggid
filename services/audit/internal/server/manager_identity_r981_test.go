package httpserver

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// (#981 R66) pin: manager identity must come from body manager_id or the
// X-User-ID header. Both empty/garbage used to fall through as uuid.Nil —
// rows landed with a zero-uuid manager (orphan attribution, invisible to
// manager-filtered ListPending; the gateway also strips X-User-ID for
// m2m/API-key callers). Mirrors the policy canon (#948 R55).
func TestAccessReviewCreate_ManagerIdentityRequired_R981(t *testing.T) {
	s := &HTTPServer{}
	const target = "/api/v1/audit/access-reviews"

	// Leg 1: no manager_id, no header -> honest 400 (old code fell to Nil).
	w := httptest.NewRecorder()
	s.handleAccessReviews(w, r946Req(target, `{"user_id":"44444444-4444-4444-4444-444444444444","roles":["r"]}`))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "manager identity") {
		t.Fatalf("missing manager identity must 400, got %d body=%s", w.Code, w.Body.String())
	}

	// Leg 2: garbage X-User-ID -> same 400 (parse failure must not fall to Nil).
	req := r946Req(target, `{"user_id":"44444444-4444-4444-4444-444444444444","roles":["r"]}`)
	req.Header.Set("X-User-ID", "not-a-uuid")
	w = httptest.NewRecorder()
	s.handleAccessReviews(w, req)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "manager identity") {
		t.Fatalf("garbage X-User-ID must 400, got %d body=%s", w.Code, w.Body.String())
	}

	// Leg 3 (discriminator): a VALID body manager_id passes the new gate and
	// proceeds toward the repo (nil pool here -> panics downstream, recovered);
	// it must NOT be answered with the manager-identity 400.
	w = httptest.NewRecorder()
	func() {
		defer func() { _ = recover() }()
		s.handleAccessReviews(w, r946Req(target, `{"manager_id":"33333333-3333-3333-3333-333333333333","user_id":"44444444-4444-4444-4444-444444444444","roles":["r"]}`))
	}()
	if strings.Contains(w.Body.String(), "manager identity") {
		t.Fatalf("valid manager_id must pass the identity gate, got %s", w.Body.String())
	}
}
