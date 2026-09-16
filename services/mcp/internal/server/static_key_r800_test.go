package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#800 R38) static-key path: exact match authenticates AND injects the
// synthetic service identity (sub=svc:mcp:<fp>) so audit rows distinguish
// callers; wrong and near-miss keys get 401.
func TestStaticKeyAuth_R800(t *testing.T) {
	const key = "test-static-key-0123456789"
	s := &Server{apiKey: key}

	newReq := func(auth string) *http.Request {
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		req.Header.Set("Authorization", auth)
		return req
	}

	t.Run("exact key passes with service identity", func(t *testing.T) {
		var gotSub any
		var reached bool
		h := s.jwtAuth(func(w http.ResponseWriter, r *http.Request) {
			reached = true
			gotSub = r.Context().Value(ctxKeyUserID{})
			w.WriteHeader(http.StatusOK)
		})
		w := httptest.NewRecorder()
		h(w, newReq("Bearer "+key))
		if !reached {
			t.Fatalf("handler not reached: %d %s", w.Code, w.Body.String())
		}
		sub, _ := gotSub.(string)
		if !strings.HasPrefix(sub, "svc:mcp:") || len(sub) != len("svc:mcp:")+16 {
			t.Fatalf("expected svc:mcp:<16-hex-fp> identity, got %q", sub)
		}
	})

	t.Run("wrong key rejected 401", func(t *testing.T) {
		h := s.jwtAuth(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("must not reach handler with wrong key")
		})
		w := httptest.NewRecorder()
		h(w, newReq("Bearer wrong-key-entirely"))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong key: got %d, want 401", w.Code)
		}
	})

	t.Run("near-miss key rejected", func(t *testing.T) {
		h := s.jwtAuth(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("must not reach handler with near-miss key")
		})
		w := httptest.NewRecorder()
		h(w, newReq("Bearer test-static-key-0123456780")) // last char differs
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("near-miss: got %d, want 401", w.Code)
		}
	})
}

// keyFingerprint: stable, short, never the key itself.
func TestKeyFingerprint_R800(t *testing.T) {
	fp := keyFingerprint("k")
	if len(fp) != 16 { // 8 bytes hex
		t.Fatalf("len=%d want 16", len(fp))
	}
	if keyFingerprint("k") != fp {
		t.Fatal("not deterministic")
	}
	if keyFingerprint("k2") == fp {
		t.Fatal("collision on trivially different keys")
	}
}
