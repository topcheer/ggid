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

func tenantCtxReq(method, target, body string) *http.Request {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	return req.WithContext(ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.New()}))
}

// (#900 R35) a non-UUID user_id must be rejected with an honest 400, not
// silently persisted as the zero UUID riding CAEP events.
func TestDevicePosture_PutInvalidUserID_R900(t *testing.T) {
	h := &HTTPHandler{devicePostureRepo: &devicePostureRepo{}}
	req := tenantCtxReq(http.MethodPut, "/api/v1/identity/devices/dev-1/posture",
		`{"user_id":"admin","checks":{}}`)
	w := httptest.NewRecorder()
	h.handleDevicePosture(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-UUID user_id, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid user_id") {
		t.Errorf("expected invalid user_id error, got: %s", w.Body.String())
	}
}

// A valid UUID must pass the parse gate - the empty repo (nil pool) makes
// Upsert a no-op/failure, but never 400 invalid user_id: this locks the
// 400-vs-continue boundary.
func TestDevicePosture_PutValidUserID_PassesParse_R900(t *testing.T) {
	h := &HTTPHandler{devicePostureRepo: &devicePostureRepo{}}
	req := tenantCtxReq(http.MethodPut, "/api/v1/identity/devices/dev-1/posture",
		`{"user_id":"`+uuid.New().String()+`","checks":{}}`)
	w := httptest.NewRecorder()
	h.handleDevicePosture(w, req)
	if w.Code == http.StatusBadRequest && strings.Contains(w.Body.String(), "invalid user_id") {
		t.Fatalf("valid UUID must pass the parse gate, got 400: %s", w.Body.String())
	}
}

// (#900 R35, #664 R56 canon) malformed JSON must be an honest 400, not a
// silent-success "completed / no users to scan".
func TestPrivilegeCreep_ScanMalformedJSON_R900(t *testing.T) {
	h := &HTTPHandler{pcRepo: &privilegeCreepRepo{}}
	req := tenantCtxReq(http.MethodPost, "/api/v1/identity/privilege-creep/scan", `{"active_user_ids":`)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handlePrivilegeCreep(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed JSON, got %d: %s", w.Code, w.Body.String())
	}
}

// Empty body stays the legitimate no-op trigger (200 completed, no users).
func TestPrivilegeCreep_ScanEmptyBody_NoOp_R900(t *testing.T) {
	h := &HTTPHandler{pcRepo: &privilegeCreepRepo{}}
	req := tenantCtxReq(http.MethodPost, "/api/v1/identity/privilege-creep/scan", "")
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handlePrivilegeCreep(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 no-op for empty body, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "no users to scan") {
		t.Errorf("expected no-op message, got: %s", w.Body.String())
	}
}

// (#901 R36) a scan body over the 1MB MaxBytesReader cap is a size
// rejection: must be 413, not a misclassified 400 "invalid JSON body".
func TestPrivilegeCreep_ScanBodyTooLarge_R36(t *testing.T) {
	h := &HTTPHandler{pcRepo: &privilegeCreepRepo{}}
	huge := `{"active_user_ids":["` + strings.Repeat("a", 2<<20) + `"]}`
	req := tenantCtxReq(http.MethodPost, "/api/v1/identity/privilege-creep/scan", huge)
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handlePrivilegeCreep(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >1MB scan body, got %d: %s (#901 R36)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "request body too large") {
		t.Fatalf("expected honest 'request body too large', got %s (#901 R36)", w.Body.String())
	}
}
