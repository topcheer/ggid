package httpserver

import (
	"net/http"
	"strings"
	"testing"
)

// (#993 R70) pin: the evidence-expiry/refresh legs must answer HONEST 501s
// instead of fabricating compliance output — GET used to return 3 hardcoded
// demo records (CC6.1/CC7.2/CC8.1, frozen dates, days param only echoed),
// POST answered "refreshed" with refreshed_count=len(control_ids) without
// touching any storage. #990/#984 precedent family.
func TestEvidenceExpiry_Honest501_r993(t *testing.T) {
	srv := newTestServer(nil, nil)

	w := doRequest(srv, "GET", "/api/v1/audit/compliance/evidence-expiry", "")
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("GET evidence-expiry: expected 501, got %d (body: %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "not implemented") {
		t.Fatalf("expected honest not-implemented message, got: %s", w.Body.String())
	}
}

func TestEvidenceRefresh_Honest501_r993(t *testing.T) {
	srv := newTestServer(nil, nil)

	w := doRequest(srv, "POST", "/api/v1/audit/compliance/evidence-refresh", `{"control_ids":["CC6.1"]}`)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("POST evidence-refresh: expected 501, got %d (body: %s)", w.Code, w.Body.String())
	}
}

func TestEvidenceRefresh_MethodNotAllowed_r993(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "PUT", "/api/v1/audit/compliance/evidence-refresh", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT evidence-refresh: expected 405, got %d", w.Code)
	}
}
