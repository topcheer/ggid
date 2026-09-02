package webauthn

// (#234 R93) regressions: getTenantAndUser must fail CLOSED when the
// authenticated user context header is absent, and must refuse ?user_id=
// values that differ from it - previously a missing X-User-ID skipped the
// ownership check entirely, turning the query parameter into the identity
// (a register-attacker-passkey-for-any-user primitive on the direct port).

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetTenantAndUser_MissingAuthHeaderFailsClosed(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/webauthn/register/begin?user_id="+victimUserID, nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	// X-User-ID deliberately absent.
	if _, _, _, err := getTenantAndUser(req); err == nil {
		t.Fatal("#234 missing X-User-ID must fail closed, got nil error")
	}
}

func TestGetTenantAndUser_QueryMustMatchAuthSubject(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/webauthn/register/begin?user_id="+victimUserID, nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-User-ID", "22222222-2222-2222-2222-222222222222")
	if _, _, _, err := getTenantAndUser(req); err == nil {
		t.Fatal("#234 user_id != authenticated subject must be refused")
	}
}

func TestGetTenantAndUser_MatchPasses(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/webauthn/register/begin?user_id="+ownerUserID, nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-User-ID", ownerUserID)
	if _, _, _, err := getTenantAndUser(req); err != nil {
		t.Fatalf("#234 matching pair must pass: %v", err)
	}
}

func TestListCredentials_OtherUserRefused(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/webauthn/credentials?user_id="+victimUserID, nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	req.Header.Set("X-User-ID", ownerUserID)
	w := httptest.NewRecorder()
	h.listCredentials(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("#234 listing another user's credentials must be 403, got %d", w.Code)
	}
}

const (
	victimUserID = "33333333-3333-3333-3333-333333333333"
	ownerUserID  = "22222222-2222-2222-2222-222222222222"
)
