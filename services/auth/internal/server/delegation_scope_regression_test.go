package server

// (#125 R52) Regression: delegation create enforces the scope-subset rule
// (requested scopes must be held by the delegator; '*' rejected; absent
// entitlement evidence fails closed) and revoke requires tenant+caller
// context (ownership is enforced in SQL; the handler gates on context).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

func delegationHandler() *Handler {
	return &Handler{delRepo: &delegationRepo{}}
}

func delegationReq(t *testing.T, method, target, body string, scopes string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	tc := &ggidtenant.Context{TenantID: uuid.New()}
	req = req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	req.Header.Set("X-User-ID", uuid.New().String())
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	return req
}

func TestDelegationCreate_WildcardScopeRejected(t *testing.T) {
	h := delegationHandler()
	body := `{"delegatee_id":"` + uuid.New().String() + `","scopes":["*"],"expires_in_hours":24}`
	w := httptest.NewRecorder()
	h.delegationCreate(w, delegationReq(t, http.MethodPost, "/api/v1/auth/delegations", body, "users:read"))
	if w.Code != http.StatusBadRequest {
		t.Errorf("wildcard scope: got %d want 400 (#125)", w.Code)
	}
}

func TestDelegationCreate_ScopeNotHeldRejected(t *testing.T) {
	h := delegationHandler()
	body := `{"delegatee_id":"` + uuid.New().String() + `","scopes":["users:delete"],"expires_in_hours":24}`
	w := httptest.NewRecorder()
	// caller holds only users:read - must NOT be able to delegate users:delete
	h.delegationCreate(w, delegationReq(t, http.MethodPost, "/api/v1/auth/delegations", body, "users:read"))
	if w.Code != http.StatusForbidden {
		t.Errorf("unheld scope: got %d want 403 (#125)", w.Code)
	}
}

func TestDelegationCreate_NoScopeEvidenceFailsClosed(t *testing.T) {
	h := delegationHandler()
	body := `{"delegatee_id":"` + uuid.New().String() + `","scopes":["users:read"],"expires_in_hours":24}`
	w := httptest.NewRecorder()
	// no X-Scopes at all -> fail closed (same stance as #60 api-keys)
	h.delegationCreate(w, delegationReq(t, http.MethodPost, "/api/v1/auth/delegations", body, ""))
	if w.Code != http.StatusForbidden {
		t.Errorf("no scope evidence: got %d want 403 (#125)", w.Code)
	}
}

func TestDelegationRevoke_RequiresContext(t *testing.T) {
	h := delegationHandler()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/delegations/dlg-x", nil)
	w := httptest.NewRecorder()
	h.delegationRevoke(w, req, "dlg-x")
	if w.Code != http.StatusBadRequest {
		t.Errorf("revoke without tenant context: got %d want 400 (#125)", w.Code)
	}
}

func TestDelegationCheck_OnlyPartiesMayQuery(t *testing.T) {
	h := delegationHandler()
	deg, dee := uuid.New(), uuid.New()
	target := "/api/v1/auth/delegations/check?delegator_id=" + deg.String() + "&delegatee_id=" + dee.String() + "&scope=users:read"
	// caller is NEITHER party -> 403, no delegation object leaked
	w := httptest.NewRecorder()
	h.delegationCheck(w, delegationReq(t, http.MethodGet, target, "", "users:read"))
	if w.Code != http.StatusForbidden {
		t.Errorf("third-party check: got %d want 403 (#125)", w.Code)
	}
}
