package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// (#441 R230) concurrent sync triggers: the second gets 409 while one runs.
func TestLDAPSyncTrigger_InFlight409(t *testing.T) {
	resetLDAPState()
	h := &HTTPHandler{}
	// seed a saved config so the handler passes the nil-config check
	ldapConfigStore.Lock()
	ldapConfigStore.config = &LDAPSyncConfig{ServerURL: "ldap://x", BaseDN: "dc=x"}
	ldapConfigStore.Unlock()
	ldapSyncState.Lock()
	ldapSyncState.status = "in_progress" // simulate a running sync
	ldapSyncState.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/ldap/sync/trigger", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	// route to the trigger arm via the switch handler
	h.handleLDAPSync(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("in-flight trigger: got %d want 409 (#441)", w.Code)
	}
}
