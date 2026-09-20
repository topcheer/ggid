package server

// (#963 R60) Regression pin: delegationCreate never parsed UUIDs for the
// delegator (X-User-ID) or delegatee_id - garbage strings passed
// ValidateDelegation and surfaced as 22P02 500s from the INSERT (both
// columns are UUID NOT NULL). Both must fail closed as 400.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func r963Req(body, userID string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/delegations", strings.NewReader(body))
	if userID != "" {
		req.Header.Set("X-User-ID", userID)
	}
	return req.WithContext(tenant.WithContext(req.Context(), &tenant.Context{
		TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111"),
	}))
}

func TestDelegationCreate_GarbageDelegatorUUID400(t *testing.T) {
	h := &Handler{delRepo: &delegationRepo{}}
	w := httptest.NewRecorder()
	body := `{"delegatee_id":"22222222-2222-2222-2222-222222222222","scopes":["read"],"expires_in_hours":2}`
	h.delegationCreate(w, r963Req(body, "definitely-not-a-uuid"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("garbage X-User-ID: got %d, want 400 (body: %s)", w.Code, w.Body.String())
	}
}

func TestDelegationCreate_GarbageDelegateeUUID400(t *testing.T) {
	h := &Handler{delRepo: &delegationRepo{}}
	w := httptest.NewRecorder()
	body := `{"delegatee_id":"not-a-uuid-either","scopes":["read"],"expires_in_hours":2}`
	h.delegationCreate(w, r963Req(body, "11111111-1111-1111-1111-111111111111"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("garbage delegatee_id: got %d, want 400 (body: %s)", w.Code, w.Body.String())
	}
}

func TestDelegationCreate_ValidUUIDsReachValidation(t *testing.T) {
	// Both IDs canonical: the UUID gates must NOT swallow the request -
	// it proceeds to downstream validation (empty scopes -> 400 invalid
	// request), proving gate ordering.
	h := &Handler{delRepo: &delegationRepo{}}
	w := httptest.NewRecorder()
	body := `{"delegatee_id":"22222222-2222-2222-2222-222222222222","scopes":[],"expires_in_hours":2}`
	h.delegationCreate(w, r963Req(body, "11111111-1111-1111-1111-111111111111"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("valid UUIDs + empty scopes: got %d, want 400 from ValidateDelegation (body: %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid request") {
		t.Fatalf("expected downstream validation error, got: %s", w.Body.String())
	}
}
