package server

// (#874/#875 R71) pins: the /mcp/audit HTTP endpoint must require the same
// audit:read scope the tools-side registry enforces (it used to hand the
// global cross-tenant ring buffer to any zero-scope JWT), and an agent
// token without an explicit mcp_servers claim must be rejected (the claim
// check used to be optional and skipped entirely on empty claims).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestAuditQuery_ScopeGate_R874(t *testing.T) {
	s := New(nil)

	// Zero-scope token: must be 403, was 200 with the whole ring buffer.
	req := httptest.NewRequest(http.MethodGet, "/mcp/audit", nil)
	w := httptest.NewRecorder()
	s.HandleAuditQuery(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("zero-scope must 403, got %d", w.Code)
	}

	// With audit:read in the token's scope set: must pass the gate.
	ctx := context.WithValue(req.Context(), ctxKeyScopes{}, "users:read audit:read")
	req = req.WithContext(ctx)
	w = httptest.NewRecorder()
	s.HandleAuditQuery(w, req)
	if w.Code == http.StatusForbidden {
		t.Fatal("audit:read scope must pass the gate")
	}

	// Empty scope claim with no server defaults: gate stays closed.
	req2 := httptest.NewRequest(http.MethodGet, "/mcp/audit", nil)
	req2 = req2.WithContext(context.WithValue(req2.Context(), ctxKeyScopes{}, ""))
	w2 := httptest.NewRecorder()
	s.HandleAuditQuery(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("empty scope claim must 403, got %d", w2.Code)
	}
}

func TestJWTAuth_AgentTokenWithoutMCPServersClaim_R875(t *testing.T) {
	s := New(nil)
	secret := []byte("test-secret-r875")
	s.jwtSecret = secret

	mint := func(extra map[string]any) string {
		claims := jwt.MapClaims{
			// jwtAuth parses with WithExpirationRequired.
			"exp": time.Now().Add(time.Hour).Unix(),
		}
		for k, v := range extra {
			claims[k] = v
		}
		tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
		if err != nil {
			t.Fatalf("mint: %v", err)
		}
		return tok
	}

	// Agent token with tenant binding but NO mcp_servers claim: the whole
	// jwtAuth chain must reject with 401 (fail-closed floor).
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+mint(map[string]any{
		"tenant_id":      "t-1",
		"agent_id":       "agt-1",
		"is_agent_token": true,
		// mcp_servers deliberately absent
	}))
	w := httptest.NewRecorder()
	s.jwtAuth(s.handleMCP)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("agent token without mcp_servers claim must 401, got %d body=%s", w.Code, w.Body.String())
	}

	// Same agent token WITH an mcp_servers claim naming this host passes the
	// claim leg (downstream handler legs decide the rest).
	req2 := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req2.Header.Set("Authorization", "Bearer "+mint(map[string]any{
		"tenant_id":      "t-1",
		"agent_id":       "agt-1",
		"is_agent_token": true,
		"mcp_servers":    []any{"example.com"},
	}))
	w2 := httptest.NewRecorder()
	req2.Host = "example.com"
	s.jwtAuth(s.handleMCP)(w2, req2)
	if w2.Code == http.StatusUnauthorized {
		t.Fatalf("agent token with valid mcp_servers claim must pass the claim leg, got 401 body=%s", w2.Body.String())
	}
}
