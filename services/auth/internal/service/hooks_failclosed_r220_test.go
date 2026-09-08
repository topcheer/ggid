package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#426 R220) an unparseable 2xx from a deny-capable pre-hook must DENY.
func TestExecuteHooks_PreHookMalformed2xxFailsClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// truncated / non-JSON body: previously swallowed -> allow.
		_, _ = w.Write([]byte(`{"allow": tr`))
	}))
	defer srv.Close()

	m := NewHookManager()
	m.RegisterHook(&AuthHook{ID: "h1", URL: srv.URL + "/cb", Event: HookPreLogin, Enabled: true})

	err := m.ExecuteHooks(context.Background(), HookEvent("pre_login"), &HookPayload{Username: "u"})
	if err == nil {
		t.Fatalf("malformed 2xx pre-hook response must fail closed, got nil (#426)")
	}
	if !strings.Contains(err.Error(), "read pre-hook response") {
		t.Fatalf("error should wrap the decode failure, got: %v (#426)", err)
	}

	// A well-formed denial still denies with the hook's message.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(HookResponse{Allow: false, Message: "blocked by policy"})
	}))
	defer srv2.Close()
	m2 := NewHookManager()
	m2.RegisterHook(&AuthHook{ID: "h2", URL: srv2.URL + "/cb", Event: HookPreLogin, Enabled: true})
	if err := m2.ExecuteHooks(context.Background(), HookEvent("pre_login"), &HookPayload{}); err == nil || !strings.Contains(err.Error(), "blocked by policy") {
		t.Fatalf("explicit denial must propagate, got: %v (#426)", err)
	}

	// A well-formed allow still allows.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(HookResponse{Allow: true})
	}))
	defer srv3.Close()
	m3 := NewHookManager()
	m3.RegisterHook(&AuthHook{ID: "h3", URL: srv3.URL + "/cb", Event: HookPreLogin, Enabled: true})
	if err := m3.ExecuteHooks(context.Background(), HookEvent("pre_login"), &HookPayload{}); err != nil {
		t.Fatalf("explicit allow must pass, got: %v (#426)", err)
	}
}
