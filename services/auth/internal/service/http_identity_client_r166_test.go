package service

// (#353 R166) regression: the identity-outage degraded fallbacks
// (["user"] roles / nil permissions) must be OBSERVABLE. The old code
// swallowed the transport error with zero logging, so a social/JIT login
// during an identity outage silently minted baseline ["user"] JWTs -
// admins lost elevation invisibly. Pointing the client at a closed server
// forces the Do-error branch; assert the error is logged.

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestGetUserRoles_OutageLogsDegradedFallback(t *testing.T) {
	// Closed server => connection refused on every call.
	srv := httptest.NewServer(nil)
	srv.Close()

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	c := NewHTTPIdentityClient(srv.URL)
	tenantID, userID := uuid.MustParse("11111111-1111-1111-1111-111111111111"), uuid.MustParse("22222222-2222-2222-2222-222222222222")

	roles, err := c.GetUserRoles(context.Background(), tenantID, userID)
	if err != nil {
		t.Fatalf("degraded mode must not surface an error (availability design), got %v", err)
	}
	if len(roles) != 1 || roles[0] != "user" {
		t.Fatalf("degraded roles must be [user], got %v", roles)
	}
	if !bytes.Contains(buf.Bytes(), []byte("identity outage: degraded roles fallback")) {
		t.Fatalf("outage fallback must be logged, got: %s", buf.String())
	}

	buf.Reset()
	perms, err := c.GetUserPermissions(context.Background(), tenantID, userID)
	if err != nil {
		t.Fatalf("degraded permissions must not surface an error, got %v", err)
	}
	if perms != nil {
		t.Fatalf("degraded permissions must be nil, got %v", perms)
	}
	if !bytes.Contains(buf.Bytes(), []byte("identity outage: degraded permissions fallback")) {
		t.Fatalf("permissions outage fallback must be logged, got: %s", buf.String())
	}
}
