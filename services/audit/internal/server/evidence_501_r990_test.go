package httpserver

import (
	"net/http"
	"testing"
)

// (#990 R69) pin: the evidence verify-integrity endpoint must answer an
// HONEST 501 instead of fabricating compliance verdicts from the hardcoded
// demo store (ev-001 soc2_audit.pdf etc. — zero writers repo-wide). Pre-fix,
// an empty body walked 3 fake records and returned a computed integrity_score
// (fabricated audit results) while every REAL evidence ID was counted as a
// mismatch (fake tampering incident).
func TestEvidenceVerifyIntegrity_Honest501_r990(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/compliance/evidence/verify-integrity", `{}`)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 honest not-implemented, got %d (body: %s)", w.Code, w.Body.String())
	}
}

// Empty body ("verify all") must be 501 too — it was the primary fabrication
// path (integrity_score over demo records).
func TestEvidenceVerifyIntegrity_EmptyBody501_r990(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/compliance/evidence/verify-integrity", "")
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 for empty-body verify-all, got %d", w.Code)
	}
}

func TestEvidenceVerifyIntegrity_MethodNotAllowed_r990(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/compliance/evidence/verify-integrity", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET, got %d", w.Code)
	}
}
