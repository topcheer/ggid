package client

// (#896 R32) defense-in-depth: do() must refuse dot-segment or
// separator-mangled paths before they ever reach the gateway, whose RBAC
// judges the raw path.

import (
	"context"
	"strings"
	"testing"
)

func TestDoRejectsUnsafePaths(t *testing.T) {
	// Unreachable endpoint: the safety check must fire before any dial.
	c := New("http://127.0.0.1:1", "", "11111111-1111-1111-1111-111111111111")
	for _, p := range []string{
		"/api/v1/roles/../users/x",
		"/api/v1/a b",
		"/api/v1/a#b",
		"/api/v1/a\\b",
	} {
		if err := c.Get(context.Background(), p, nil); err == nil {
			t.Errorf("expected rejection for path %q", p)
		} else if !strings.Contains(err.Error(), "safety check") {
			t.Errorf("path %q: expected safety-check rejection, got: %v", p, err)
		}
	}

	// A legitimate query path must NOT be rejected by the safety check
	// (it will still fail to dial on port 1 - that error is fine).
	err := c.Get(context.Background(), "/api/v1/users?page=1&limit=50", nil)
	if err == nil || strings.Contains(err.Error(), "safety check") {
		t.Errorf("valid query path must not hit the safety check, got: %v", err)
	}
}
