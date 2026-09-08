package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#437 R226) process-global config writes are platform:admin-only; reads
// require any admin scope.
func TestLDAPAndImportConfig_GateArms(t *testing.T) {
	h := &HTTPHandler{}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		scopes string
		want   int
	}{
		{"ldap PUT tenant:admin", http.MethodPut, "/api/v1/identity/ldap/sync/config", "tenant:admin", http.StatusForbidden},
		{"ldap PUT platform:admin", http.MethodPut, "/api/v1/identity/ldap/sync/config", "platform:admin", http.StatusOK},
		{"import PUT tenant:admin", http.MethodPut, "/api/v1/identity/import-validation/config", "tenant:admin", http.StatusForbidden},
		{"import PUT platform:admin", http.MethodPut, "/api/v1/identity/import-validation/config", "platform:admin", http.StatusOK},
		{"import GET ungated", http.MethodGet, "/api/v1/identity/import-validation/config", "", http.StatusForbidden},
	} {
		var body *bytes.Buffer
		if tc.method == http.MethodPut {
			if tc.path == "/api/v1/identity/ldap/sync/config" {
				body = bytes.NewBufferString(`{"server_url":"ldap://x","bind_dn":"cn=a","bind_password":"p","base_dn":"dc=x","user_filter":"(objectClass=*)"}`)
			} else {
				body = bytes.NewBufferString(`{"max_batch_size":100}`)
			}
		} else {
			body = bytes.NewBufferString("")
		}
		req := httptest.NewRequest(tc.method, tc.path, body)
		if tc.scopes != "" {
			req.Header.Set("X-Scopes", tc.scopes)
		}
		w := httptest.NewRecorder()
		switch {
		case tc.path == "/api/v1/identity/ldap/sync/config":
			h.handleLDAPSyncConfig(w, req)
		default:
			h.handleImportValidationConfig(w, req)
		}
		if w.Code != tc.want {
			t.Fatalf("%s: got %d want %d (#437)", tc.name, w.Code, tc.want)
		}
	}
}
