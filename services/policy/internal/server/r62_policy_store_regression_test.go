package httpserver

// (#156 R62) Regressions: the policy map repo must fail honestly when no
// database is configured (Store/Delete used to return nil = fabricated
// success while discarding the data), and policy write handlers must
// surface store errors as 503 instead of ignoring them.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPolicyMapRepo_PoolNil_FailsHonestly(t *testing.T) {
	repo := NewPolicyMapRepo(nil)
	if err := repo.Store(context.Background(), "policy_abac_groups", "x", map[string]any{"a": 1}); err == nil {
		t.Fatal("Store with pool==nil must return an error, not fabricated success (#156)")
	}
	if err := repo.Delete(context.Background(), "policy_abac_groups", "x"); err == nil {
		t.Fatal("Delete with pool==nil must return an error (#156)")
	}
}

func TestPolicyHandler_StoreError_Yields503(t *testing.T) {
	s := &HTTPServer{policyMap: NewPolicyMapRepo(nil)}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policy/abac/groups",
		strings.NewReader(`{"name":"g1","logic":"AND"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.handleABACGroups(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST with unavailable store: got %d want 503 (#156): %s", rr.Code, rr.Body.String())
	}
}
