package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// (#1000 R77) fabricated-output family round 4: timeline answered 8
// hardcoded demo events as a real activity feed (console timeline pages
// rendered them for real users); merge executed only DeactivateUser and
// fabricated a 5-step "completed" migration report; rebac sync answered
// success-shaped zeros. All three now answer honest 501s per the #999
// canon, with the admin/tenant gates kept ahead of the 501.
func TestFabricated501_R1000(t *testing.T) {
	h := &HTTPHandler{}

	// timeline: GET -> 501, no fabricated markers in the body.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/00000000-0000-0000-0000-000000000000/timeline", nil)
	rr := httptest.NewRecorder()
	h.handleUserTimeline(rr, req)
	if rr.Code != http.StatusNotImplemented {
		t.Errorf("timeline: expected 501, got %d: %s", rr.Code, rr.Body.String())
	}
	for _, marker := range []string{"192.168.1.50", "Chrome/macOS", "developer", "dashboard-app", "generated_at"} {
		if strings.Contains(rr.Body.String(), marker) {
			t.Errorf("timeline: fabricated marker %q leaked in 501 body", marker)
		}
	}

	// timeline: non-GET still 405.
	reqM := httptest.NewRequest(http.MethodPost, "/api/v1/users/00000000-0000-0000-0000-000000000000/timeline", nil)
	rrM := httptest.NewRecorder()
	h.handleUserTimeline(rrM, reqM)
	if rrM.Code != http.StatusMethodNotAllowed {
		t.Errorf("timeline POST: expected 405, got %d", rrM.Code)
	}

	// merge: POST -> 501, no "merged"/"completed" fabrication, and crucially
	// no deactivation side effect can be reported as success anymore.
	mergeReq := httptest.NewRequest(http.MethodPost, "/api/v1/users/00000000-0000-0000-0000-000000000000/merge",
		strings.NewReader(`{"source_user_id":"11111111-1111-1111-1111-111111111111","reason":"dup"}`))
	mergeRR := httptest.NewRecorder()
	h.handleMerge(mergeReq.Context(), uuid.New(), mergeRR, mergeReq)
	if mergeRR.Code != http.StatusNotImplemented {
		t.Errorf("merge: expected 501, got %d: %s", mergeRR.Code, mergeRR.Body.String())
	}
	if strings.Contains(mergeRR.Body.String(), "migrate_") || strings.Contains(mergeRR.Body.String(), "\"merged\"") {
		t.Errorf("merge: fabricated migration report leaked in 501 body")
	}

	// merge: non-POST still 405.
	mergeReqM := httptest.NewRequest(http.MethodGet, "/api/v1/users/00000000-0000-0000-0000-000000000000/merge", nil)
	mergeRRM := httptest.NewRecorder()
	h.handleMerge(mergeReqM.Context(), uuid.New(), mergeRRM, mergeReqM)
	if mergeRRM.Code != http.StatusMethodNotAllowed {
		t.Errorf("merge GET: expected 405, got %d", mergeRRM.Code)
	}

	// rebac sync: no admin scope -> 403 gate first (sdjwt gate regression
	// already pins this), then with gate+tenant -> 501, no success-shaped
	// zeros and no divergent nil-repo envelope.
	syncReq := httptest.NewRequest(http.MethodPost, "/api/v1/identity/rebac/sync-rbac", strings.NewReader(`{}`))
	syncReq.Header.Set("X-Scopes", "tenant:admin")
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	syncReq = syncReq.WithContext(ggidtenant.WithContext(context.Background(), tc))
	syncRR := httptest.NewRecorder()
	h.handleReBACSyncRBAC(syncRR, syncReq)
	if syncRR.Code != http.StatusNotImplemented {
		t.Errorf("rebac sync: expected 501, got %d: %s", syncRR.Code, syncRR.Body.String())
	}
	if strings.Contains(syncRR.Body.String(), "synced_count") || strings.Contains(syncRR.Body.String(), "\"relations\"") {
		t.Errorf("rebac sync: success-shaped zero envelope leaked in 501 body")
	}

	// rebac sync: tenant-less -> 400 (gate contract preserved ahead of 501).
	syncReq2 := httptest.NewRequest(http.MethodPost, "/api/v1/identity/rebac/sync-rbac", strings.NewReader(`{}`))
	syncReq2.Header.Set("X-Scopes", "tenant:admin")
	syncRR2 := httptest.NewRecorder()
	h.handleReBACSyncRBAC(syncRR2, syncReq2)
	if syncRR2.Code != http.StatusBadRequest {
		t.Errorf("rebac sync tenant-less: expected 400, got %d", syncRR2.Code)
	}
}
