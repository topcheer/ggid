package httpserver

// (#636 R47) compliance-gap update quad pins: PATCH accepted, gap id parsed
// from the right path segment, unknown ids 404 (was silent no-op 200),
// console enum spellings accepted.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComplianceGap_UpdateFlow(t *testing.T) {
	s := &HTTPServer{}
	// find a seeded gap id via GET
	rr := httptest.NewRecorder()
	s.handleComplianceGaps(rr, func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/gaps", nil)
		r.Header.Set("X-Scopes", "platform:admin")
		return r
	}())
	if rr.Code != http.StatusOK {
		t.Fatalf("list must 200, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `"id"`) {
		t.Fatal("expected seeded gaps")
	}
	// any seeded id: reuse one from the list body is brittle; instead seed
	gapMu.Lock()
	orig := gaps
	gaps = append([]ComplianceGap{}, orig...)
	probe := "gap-pin-636"
	gaps = append(gaps, ComplianceGap{ID: probe, Framework: "soc2", Status: "open"})
	gapMu.Unlock()
	defer func() { gapMu.Lock(); gaps = orig; gapMu.Unlock() }()

	// PATCH (console's verb) with the console spelling "remediated".
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/audit/compliance/gaps/"+probe,
		strings.NewReader(`{"status":"remediated"}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#672 R59) gated
	w := httptest.NewRecorder()
	s.handleComplianceGaps(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("console PATCH + remediated must 200, got %d: %s", w.Code, w.Body.String())
	}

	// Unknown id: honest 404 (was silent no-op 200 "updated").
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/audit/compliance/gaps/no-such-gap-636",
		strings.NewReader(`{"status":"resolved"}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#672 R59) gated
	w = httptest.NewRecorder()
	s.handleComplianceGaps(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown gap must 404, got %d: %s", w.Code, w.Body.String())
	}

	// Legacy POST .../update shape still works (index-5 parsing).
	req = httptest.NewRequest(http.MethodPost, "/api/v1/audit/compliance/gaps/"+probe+"/update",
		strings.NewReader(`{"status":"accepted_risk"}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#672 R59) gated
	w = httptest.NewRecorder()
	s.handleComplianceGaps(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy POST update must 200, got %d: %s", w.Code, w.Body.String())
	}

	// Bogus status still 400 (#490 pin continuity).
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/audit/compliance/gaps/"+probe,
		strings.NewReader(`{"status":"whatever"}`))
	req.Header.Set("X-Scopes", "platform:admin") // (#672 R59) gated
	w = httptest.NewRecorder()
	s.handleComplianceGaps(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bogus status must 400, got %d", w.Code)
	}
}

// (#672 R59) the gaps face is gated: no scope = 403.
func TestComplianceGaps_Gated_R59(t *testing.T) {
	s := &HTTPServer{}
	rr := httptest.NewRecorder()
	s.handleComplianceGaps(rr, httptest.NewRequest(http.MethodGet, "/api/v1/audit/compliance/gaps", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("ungated gaps read must 403, got %d", rr.Code)
	}
}
