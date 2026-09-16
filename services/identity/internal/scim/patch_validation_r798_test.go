package scim

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// (#798 R37) the single-op PATCH endpoint: wrong value type -> 400
// invalidValue (RFC 7644 §3.5.2, was a silent no-op), operations count
// capped at 32, body capped at 1MB.
func TestPatchUser_Validation_R798(t *testing.T) {
	h := newBulkTestHandler()

	// create a user via the same bulk scaffold
	createBody := `{"Operations": [{"method": "POST", "path": "/Users", "bulkId": "c",
		"data": {"userName": "pv", "emails": [{"value": "pv@test.com"}], "displayName": "Old"}}]}`
	reqC := httptest.NewRequest("POST", "/scim/v2/Bulk", strings.NewReader(createBody))
	reqC.Header.Set("X-Tenant-ID", testTenantID)
	wC := httptest.NewRecorder()
	h.handleBulk(wC, reqC)
	body := wC.Body.String()
	idBegin := strings.Index(body, "/scim/v2/Users/")
	if idBegin < 0 {
		t.Fatal("create failed: " + body)
	}
	rest := body[idBegin+len("/scim/v2/Users/"):]
	userID := rest[:strings.IndexAny(rest, "\"")]

	// (a) wrong value type: displayName as number -> 400
	badType := `{"Operations": [{"op": "replace", "path": "displayName", "value": 42}]}`
	req := httptest.NewRequest("PATCH", "/scim/v2/Users/"+userID, strings.NewReader(badType))
	req.Header.Set("X-Tenant-ID", testTenantID)
	w := httptest.NewRecorder()
	h.patchUser(bulkTestCtx(), w, req, mustUUID(t, userID))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "invalid value type") {
		t.Fatalf("wrong-type value: got %d %s, want 400 invalid value type", w.Code, w.Body.String())
	}

	// (b) wrong value type: active as string -> 400
	badActive := `{"Operations": [{"op": "replace", "path": "active", "value": "yes"}]}`
	req2 := httptest.NewRequest("PATCH", "/scim/v2/Users/"+userID, strings.NewReader(badActive))
	req2.Header.Set("X-Tenant-ID", testTenantID)
	w2 := httptest.NewRecorder()
	h.patchUser(bulkTestCtx(), w2, req2, mustUUID(t, userID))
	if w2.Code != 400 || !strings.Contains(w2.Body.String(), "invalid value type") {
		t.Fatalf("wrong-type active: got %d %s, want 400 invalid value type", w2.Code, w2.Body.String())
	}

	// (c) >32 operations -> 400
	var sb strings.Builder
	sb.WriteString(`{"Operations": [`)
	for i := 0; i < 33; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"op": "replace", "path": "displayName", "value": "x"}`)
	}
	sb.WriteString(`]}`)
	req3 := httptest.NewRequest("PATCH", "/scim/v2/Users/"+userID, strings.NewReader(sb.String()))
	req3.Header.Set("X-Tenant-ID", testTenantID)
	w3 := httptest.NewRecorder()
	h.patchUser(bulkTestCtx(), w3, req3, mustUUID(t, userID))
	if w3.Code != 400 || !strings.Contains(w3.Body.String(), "too many patch operations") {
		t.Fatalf("ops cap: got %d %s, want 400 too many patch operations", w3.Code, w3.Body.String())
	}
}

func mustUUID(t *testing.T, s string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(s)
	if err != nil {
		t.Fatalf("bad uuid %q: %v", s, err)
	}
	return id
}

// (#798 D3 R37) the bulk channel's EMBEDDED patch operations carry the same
// 32 cap as the single-op path: the envelope's 1000-op limit is not a
// per-op-operations limit.
func TestBulkPatch_EmbeddedOpsCap_R798(t *testing.T) {
	h := newBulkTestHandler()
	createBody := `{"Operations": [{"method": "POST", "path": "/Users", "bulkId": "c",
		"data": {"userName": "emb", "emails": [{"value": "emb@test.com"}]}}]}`
	reqC := httptest.NewRequest("POST", "/scim/v2/Bulk", strings.NewReader(createBody))
	reqC.Header.Set("X-Tenant-ID", testTenantID)
	wC := httptest.NewRecorder()
	h.handleBulk(wC, reqC)
	body := wC.Body.String()
	idBegin := strings.Index(body, "/scim/v2/Users/")
	if idBegin < 0 {
		t.Fatal("create failed: " + body)
	}
	rest := body[idBegin+len("/scim/v2/Users/"):]
	userID := rest[:strings.IndexAny(rest, "\"")]

	var sb strings.Builder
	sb.WriteString(`{"Operations": [{"method": "PATCH", "path": "/Users/` + userID + `", "bulkId": "p", "data": {"Operations": [`)
	for i := 0; i < 33; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"op": "replace", "path": "displayName", "value": "x"}`)
	}
	sb.WriteString(`]}}]}`)
	req := httptest.NewRequest("POST", "/scim/v2/Bulk", strings.NewReader(sb.String()))
	req.Header.Set("X-Tenant-ID", testTenantID)
	w := httptest.NewRecorder()
	h.handleBulk(w, req)
	if !strings.Contains(w.Body.String(), `"status":"400"`) && !strings.Contains(w.Body.String(), `"status": "400"`) {
		t.Fatalf("embedded ops cap: got %s, want per-op 400", w.Body.String())
	}
}
