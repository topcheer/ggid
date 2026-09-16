package httpserver

// (#785 V1-V3 R32) companions: the org/dept/membership write paths lacked the
// caps their teams sibling got in #689 R66 - org/dept name uncapped against
// VARCHAR(200), members title uncapped against VARCHAR(100), and a malformed
// manager_id was silently swallowed (200 + unchanged manager).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func r32OrgReq(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", testTenantID)
	req.Header.Set("X-Scopes", "tenant:admin")
	return req
}

func TestOrgUpdate_NameCap_R32(t *testing.T) {
	mux := newTestOrgMux()
	orgID := "550e8400-e29b-41d4-a716-446655440001"
	long := fmt.Sprintf(`{"name":"%s"}`, strings.Repeat("x", 250))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r32OrgReq(http.MethodPut, "/api/v1/orgs/"+orgID, long))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("over-long org name: want 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestDeptUpdate_NameCapAndManagerID_R32(t *testing.T) {
	mux := newTestOrgMux()
	orgID := "550e8400-e29b-41d4-a716-446655440001"
	// Create a department under the pre-populated test org.
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r32OrgReq(http.MethodPost, "/api/v1/departments", `{"org_id":"`+orgID+`","name":"Eng"}`))
	if w.Code != http.StatusCreated && w.Code != http.StatusOK {
		t.Fatalf("create dept failed: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if !jsonDecode(t, w.Body.String(), &created) || created.ID == "" {
		t.Fatalf("could not read created dept id: %s", w.Body.String())
	}
	// Over-long name -> 400.
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r32OrgReq(http.MethodPut, "/api/v1/departments/"+created.ID,
		fmt.Sprintf(`{"name":"%s"}`, strings.Repeat("y", 250))))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("over-long dept name: want 400, got %d", w.Code)
	}
	// Malformed manager_id -> 400 (was silently swallowed with a 200).
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r32OrgReq(http.MethodPut, "/api/v1/departments/"+created.ID, `{"manager_id":"not-a-uuid"}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed manager_id: want 400, got %d (was silent 200 no-op)", w.Code)
	}
}

func TestOrgMembers_TitleCap_R32(t *testing.T) {
	mux := newTestOrgMux()
	orgID := "550e8400-e29b-41d4-a716-446655440001"
	uid := uuid.New().String()
	body := fmt.Sprintf(`{"user_id":"%s","title":"%s"}`, uid, strings.Repeat("t", 150))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r32OrgReq(http.MethodPost, "/api/v1/orgs/"+orgID+"/members", body))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("over-long title: want 400, got %d: %s", w.Code, w.Body.String())
	}
}

func jsonDecode(t *testing.T, s string, v any) bool {
	t.Helper()
	return json.Unmarshal([]byte(s), v) == nil
}
