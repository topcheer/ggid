package tools

// (#896 R32) regression tests: MCP tool ID args are path-injected into
// gateway request paths. Before the fix, a crafted ID ("../users/x",
// "x?admin=1", "a#b") rewrote the outbound route past the tool's
// scope-declared surface. Every path-injecting tool must reject malformed
// IDs before any HTTP request is assembled.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ggid/ggid/services/mcp/internal/client"
	"github.com/google/uuid"
)

func TestArgPathIDCharset(t *testing.T) {
	for _, s := range []string{
		"0192f0c0-1f1e-7cc0-9abf-a4a1a1c20000",
		"web-app_1",
		"ABC123",
		"42",
	} {
		if _, ok := argPathID(map[string]any{"id": s}, "id"); !ok {
			t.Errorf("expected %q to be valid", s)
		}
	}
	for _, s := range []string{
		"",
		"../users/victim",
		"x?admin=1",
		"a#b",
		"a b",
		"a/b",
		"a%2f",
		"a&b",
		"a=b",
		"a+b",
		"a.b",
		strings.Repeat("a", 129),
	} {
		if _, ok := argPathID(map[string]any{"id": s}, "id"); ok {
			t.Errorf("expected %q to be invalid", s)
		}
	}
	if _, ok := argPathID(map[string]any{}, "id"); ok {
		t.Error("missing key must be invalid")
	}
	if _, ok := argPathID(nil, "id"); ok {
		t.Error("nil args must be invalid")
	}
}

func TestArgIntRangeFallback(t *testing.T) {
	const def = 50
	cases := []struct {
		name string
		in   any
		want int
	}{
		{"fraction", float64(1.5), def},
		{"negative", float64(-1), def},
		{"overflow", float64(1e12), def},
		{"nan", math.NaN(), def},
		{"inf", math.Inf(1), def},
		{"int-negative", -3, def},
		{"ok-float", float64(7), 7},
		{"ok-int", 9, 9},
	}
	for _, tc := range cases {
		if got := argInt(map[string]any{"k": tc.in}, "k", def); got != tc.want {
			t.Errorf("%s: argInt(%v) = %d, want %d", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestPathToolsRejectInjectedIDs walks every path-injecting tool with a
// battery of malicious ID values. The gateway stub must never be hit by
// a rejected request; valid IDs must flow through.
func TestPathToolsRejectInjectedIDs(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c := client.New(srv.URL, "test-token", "11111111-1111-1111-1111-111111111111")

	malicious := []string{
		"../users/victim", // dot-segment: rewrite outbound route
		"victim?admin=1",  // query injection
		"a#b",             // fragment truncation
		"a b",             // whitespace (url.Parse failure)
		"a/b",             // path separator
		"%2e%2e%2f",       // percent-encoding
		"",                // empty
	}
	tools := []struct {
		name string
		key  string   // key fuzzed with malicious values
		all  []string // every ID key the handler requires (valid pass)
	}{
		{"get_user", "user_id", nil},
		{"lock_user", "user_id", nil},
		{"unlock_user", "user_id", nil},
		{"delete_user", "user_id", nil},
		{"update_user", "user_id", nil},
		{"delete_role", "role_id", nil},
		{"remove_user_role", "user_id", []string{"user_id", "role_id"}},
		{"delete_policy", "policy_id", nil},
		{"assign_role", "user_id", nil},
		{"list_user_roles", "user_id", nil},
		{"delete_oauth_client", "client_id", nil},
		{"assign_permission_to_role", "role_id", nil},
		{"list_role_permissions", "role_id", nil},
		{"delete_webhook", "webhook_id", nil},
		{"delete_api_key", "key_id", nil},
		{"list_departments", "org_id", nil},
		{"list_teams", "org_id", nil},
	}
	r := NewRegistry()
	ctx := context.Background()
	for _, tc := range tools {
		tool, ok := r.Find(tc.name)
		if !ok {
			t.Fatalf("tool %s not found", tc.name)
		}
		for _, bad := range malicious {
			args := map[string]any{tc.key: bad}
			if _, err := tool.Handler(ctx, c, args); err == nil {
				t.Errorf("%s: expected error for %s=%q, got nil", tc.name, tc.key, bad)
			}
		}
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("gateway stub was hit %d times by rejected requests; expected 0", n)
	}

	// Valid IDs flow through unchanged.
	valid := uuid.NewString()
	for _, tc := range tools {
		tool, ok := r.Find(tc.name)
		if !ok {
			t.Fatalf("tool %s not found", tc.name)
		}
		args := map[string]any{tc.key: valid}
		for _, k := range tc.all {
			args[k] = uuid.NewString()
		}
		if _, err := tool.Handler(ctx, c, args); err != nil {
			t.Errorf("%s: valid ID rejected: %v", tc.name, err)
		}
	}
	if n := atomic.LoadInt32(&hits); n == 0 {
		t.Error("gateway stub was never hit with valid IDs")
	}
}

// TestAuditActionQueryEscape (#896 R32 follow-up): the action filter is a
// free-form string (e.g. user.login) so it is QueryEscape'd rather than
// charset-validated; injected separators must arrive percent-encoded.
func TestAuditActionQueryEscape(t *testing.T) {
	var mu sync.Mutex
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.URL.RawQuery
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c := client.New(srv.URL, "test-token", "11111111-1111-1111-1111-111111111111")
	tool, ok := NewRegistry().Find("list_audit_events")
	if !ok {
		t.Fatal("list_audit_events not found")
	}
	if _, err := tool.Handler(context.Background(), c, map[string]any{"action": "user.login&limit=1#x"}); err != nil {
		t.Fatalf("handler error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got != "page_size=50&action=user.login%26limit%3D1%23x" {
		t.Errorf("action not escaped, raw query = %q", got)
	}
}

// TestExportUsersFormatWhitelist: format is a schema enum (csv|json) that
// previously flowed raw into the query string.
func TestExportUsersFormatWhitelist(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c := client.New(srv.URL, "test-token", "11111111-1111-1111-1111-111111111111")
	tool, ok := NewRegistry().Find("export_users")
	if !ok {
		t.Fatal("export_users not found")
	}
	for _, bad := range []string{"csv&limit=1", "csv#x", "../x", "xml"} {
		if _, err := tool.Handler(context.Background(), c, map[string]any{"format": bad}); err == nil {
			t.Errorf("expected error for format=%q", bad)
		}
	}
}
