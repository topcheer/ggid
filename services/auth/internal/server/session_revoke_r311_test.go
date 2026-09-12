package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// (#538 V1 R311) vault rows carry no tenant binding, so cross-user access
// (read AND write) is platform:admin only - a tenant:admin of ANY tenant
// used to pass the gate and reach another user's stored credential.
func TestCredentialVault_CrossUserTenantAdminDenied_R311(t *testing.T) {
	h := &Handler{}
	other := "11111111-2222-3333-4444-555555555555"

	// GET arm: tenant:admin reading another user's credential -> 403.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/credentials/cred-k?user_id="+other, nil)
	req.Header.Set("X-User-ID", "99999999-9999-9999-9999-999999999999")
	req.Header.Set("X-Scopes", "tenant:admin")
	rr := httptest.NewRecorder()
	h.handleCredentialVault(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-user tenant:admin GET must be 403, got %d (#538 V1 R311)", rr.Code)
	}

	// POST arm: same narrowing on the write side.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/credential-vault",
		strings.NewReader(`{"user_id":"`+other+`","key":"k","value":"v"}`))
	req.Header.Set("X-User-ID", "99999999-9999-9999-9999-999999999999")
	req.Header.Set("X-Scopes", "tenant:admin")
	rr = httptest.NewRecorder()
	h.handleCredentialVault(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-user tenant:admin POST must be 403, got %d (#538 V1 R311)", rr.Code)
	}
}

// (#538 V2 R311) a session with an EMPTY TenantID used to bypass the
// cross-tenant check entirely (tenant admin could revoke it + blacklist
// its JTI); un-tenanted sessions are now platform-admin-only to revoke.
func TestSessionRevoke_EmptyTenantSessionDenied_R311(t *testing.T) {
	h := &Handler{}
	sid := "sess-empty-tenant"
	sessionStore.mu.Lock()
	prev, had := sessionStore.sessions[sid]
	sessionStore.sessions[sid] = &RevocableSession{
		SessionID: sid, TenantID: "", TokenJTI: "jti-r311",
		CreatedAt: time.Now().UTC(),
	}
	sessionStore.mu.Unlock()
	defer func() {
		sessionStore.mu.Lock()
		if had {
			sessionStore.sessions[sid] = prev
		} else {
			delete(sessionStore.sessions, sid)
		}
		sessionStore.mu.Unlock()
	}()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sessions/revoke",
		strings.NewReader(`{"session_ids":["`+sid+`"],"reason":"t"}`))
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	rr := httptest.NewRecorder()
	h.handleRevokeSessions(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("handler must answer 200 with a failed entry, got %d (#538 V2 R311)", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "cross-tenant revocation denied") {
		t.Fatalf("empty-tenant session must be denied for tenant:admin, body: %s (#538 V2 R311)", rr.Body.String())
	}
	if IsSessionRevoked("jti-r311") {
		t.Fatalf("empty-tenant session JTI must NOT be blacklisted by a tenant admin (#538 V2 R311)")
	}
}
