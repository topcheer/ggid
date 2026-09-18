package server

// (#874/#875 R71) pins: the /mcp/audit HTTP endpoint must require the same
// audit:read scope the tools-side registry enforces (it used to hand the
// global cross-tenant ring buffer to any zero-scope JWT), and an agent
// token without an explicit mcp_servers claim must be rejected (the claim
// check used to be optional and skipped entirely on empty claims).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestToolCall_InsufficientScopes_Code_R877(t *testing.T) {
	s := New(nil)
	s.jwtSecret = []byte("test-secret-r877")

	claims := jwt.MapClaims{
		"exp":       time.Now().Add(time.Hour).Unix(),
		"tenant_id": "t-1",
		"scope":     "users:read", // no tool scopes
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.jwtSecret)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_audit_events","arguments":{}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.jwtAuth(s.handleMCP)(w, req)

	// (#877 R72) a scope denial must use the authz-family -3200N code,
	// not the JSON-RPC -32603 internal-error code.
	var resp struct {
		Error *struct {
			Code int    `json:"code"`
			Msg  string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if resp.Error == nil {
		t.Fatalf("expected JSON-RPC error, got %s", w.Body.String())
	}
	if resp.Error.Code != -32003 {
		t.Fatalf("scope denial must be -32003, got %d", resp.Error.Code)
	}
	if resp.Error.Code == -32603 {
		t.Fatal("scope denial must NOT be -32603 internal error")
	}
}
