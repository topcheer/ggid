package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#515 R300) POST /oauth/clients/{id}/scopes used to persist caller scopes
// verbatim (bypassing the FilterSafeScopes canon applied by
// CreateClient/UpdateClientMetadata) and the single-scope DELETE was a
// stubbed 200 that never touched the store. Direct handler calls against a
// fresh in-memory map repo (mapRepoVar seam, #225 R89 pattern).
func withFreshMapRepo(t *testing.T) {
	t.Helper()
	orig := mapRepoVar
	mapRepoVar = newOAuthMapRepo(nil)
	t.Cleanup(func() { mapRepoVar = orig })
}

func doScope(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	w := httptest.NewRecorder()
	handleClientScopes(w, req)
	return w
}

func TestClientScopes_UnsafeScopesFiltered_R300(t *testing.T) {
	withFreshMapRepo(t)
	w := doScope(t, http.MethodPost, "/api/v1/oauth/clients/abc/scopes",
		`{"scopes":["profile","email","admin","Platform:all","tenant:x","","openid"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST must be 200, got %d body=%s (#515 R300)", w.Code, w.Body.String())
	}
	var resp struct {
		Scopes []string `json:"scopes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Scopes) != 3 { // profile, email, openid + nothing else
		t.Fatalf("unsafe scopes must be stripped (admin/Platform:all/tenant:x/empty), got %v (#515 R300)", resp.Scopes)
	}
	for _, s := range resp.Scopes {
		low := strings.ToLower(s)
		if low == "admin" || strings.HasPrefix(low, "platform:") || strings.HasPrefix(low, "tenant:") {
			t.Fatalf("unsafe scope %q survived the filter (#515 R300)", s)
		}
	}
	// store must hold the filtered set, not the raw request
	row, err := mapRepoVar.Get(context.Background(), "oauth_client_scopes", "abc")
	if err != nil || row == nil {
		t.Fatalf("store must hold the binding: err=%v row=%v (#515 R300)", err, row)
	}
	stored, _ := row["scopes"].([]string)
	if len(stored) != 3 { // in-memory fallback keeps []string round-trip
		t.Fatalf("stored scopes must be filtered, got %v (#515 R300)", stored)
	}
}

func TestClientScopes_DeleteSingleRemovesExactly_R300(t *testing.T) {
	withFreshMapRepo(t)
	doScope(t, http.MethodPost, "/api/v1/oauth/clients/abc/scopes", `{"scopes":["profile","email"]}`)
	w := doScope(t, http.MethodDelete, "/api/v1/oauth/clients/abc/scopes/profile", "")
	if w.Code != http.StatusOK {
		t.Fatalf("single-scope DELETE must be 200, got %d body=%s (#515 R300)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"remaining"`) || !strings.Contains(w.Body.String(), "email") {
		t.Fatalf("DELETE must report the real remaining set, got %s (#515 R300)", w.Body.String())
	}
	row, _ := mapRepoVar.Get(context.Background(), "oauth_client_scopes", "abc")
	stored, _ := row["scopes"].([]string)
	if len(stored) != 1 || stored[0] != "email" {
		t.Fatalf("store must hold exactly [email] after removal, got %v (#515 R300)", stored)
	}
	// deleting the last scope removes the binding entirely
	w = doScope(t, http.MethodDelete, "/api/v1/oauth/clients/abc/scopes/email", "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("removing the last scope must 204, got %d (#515 R300)", w.Code)
	}
	if row, _ := mapRepoVar.Get(context.Background(), "oauth_client_scopes", "abc"); row != nil {
		t.Fatalf("binding must be gone after last scope removal (#515 R300)")
	}
}

func TestClientScopes_DeleteSingleNoBinding_R300(t *testing.T) {
	withFreshMapRepo(t)
	w := doScope(t, http.MethodDelete, "/api/v1/oauth/clients/ghost/scopes/profile", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("DELETE with no binding must be 404, got %d (#515 R300)", w.Code)
	}
}
