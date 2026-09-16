package httpserver

// (#787 E1 R33) companion: the batch-revoke handler never revoked anything -
// it counted the REQUEST ids as "revoked: N, status: completed" over a
// policyMap record with zero repo-wide consumers. Honest 501 now.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrivilegedAccessBatchRevoke_Honest501_R33(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/privileged-access/batch-revoke",
		strings.NewReader(`{"account_ids":["550e8400-e29b-41d4-a716-446655440001"],"reason":"offboard"}`))
	w := httptest.NewRecorder()
	s.handlePrivilegedAccessBatchRevoke(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("unimplemented batch revoke must 501, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "completed") {
		t.Fatal("must not report completed for an unperformed revocation")
	}
}
