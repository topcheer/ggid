package server

// (#77 R35) Regression: a panicking MCP handler must surface a JSON-RPC
// -32603 envelope instead of dropping the connection.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRecoverMiddleware_PanicReturnsJSONRPCError(t *testing.T) {
	s := &Server{}
	panicking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("simulated tool panic")
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	s.recoverMiddleware(panicking).ServeHTTP(w, req)

	// JSON-RPC-over-HTTP convention: transport 200, protocol error in the
	// envelope (writeJSONRPCError's established shape).
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 transport status, got %d (body: %s)", w.Code, w.Body.String())
	}
	var resp struct {
		Error struct {
			Code int    `json:"code"`
			Msg  string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("expected JSON-RPC error envelope, got non-JSON body: %s", w.Body.String())
	}
	if resp.Error.Code != -32603 {
		t.Fatalf("expected JSON-RPC -32603 internal error, got %d", resp.Error.Code)
	}
}

func TestRecoverMiddleware_NoPanicPassthrough(t *testing.T) {
	s := &Server{}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	s.recoverMiddleware(ok).ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 passthrough, got %d", w.Code)
	}
}
