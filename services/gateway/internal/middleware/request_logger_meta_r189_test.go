package middleware

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#384 R189 sa-137/sa-138) contexts are one-way: every inner middleware's
// r.WithContext enrichment never propagated back to the RequestLogger's
// captured request, so user_id/tenant_id were empty on 100% of gateway
// access logs. The RequestMeta holder fixes the direction; pinned here.
func TestRequestLogger_InnerIdentityVisible(t *testing.T) {
	var buf bytes.Buffer
	sl := &StructuredLogger{logger: log.New(&buf, "", 0), service: "test-gateway"}

	handler := RequestLogger(sl)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate JWTAuth/TenantResolver inner enrichment: ctx values are
		// one-way (invisible to the logger's captured r) - only the holder
		// note can carry identity back up (#384).
		ctx := context.WithValue(r.Context(), UserIDKey, "user-42")
		ctx = context.WithValue(ctx, TenantIDKey, "tenant-7")
		noteRequestIdentity(r.WithContext(ctx), "user-42", "tenant-7")
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	line := buf.String()
	if !strings.Contains(line, `"user_id":"user-42"`) {
		t.Fatalf("access log must carry inner user_id, got: %s", line)
	}
	if !strings.Contains(line, `"tenant_id":"tenant-7"`) {
		t.Fatalf("access log must carry inner tenant_id, got: %s", line)
	}
}

func TestRequestMeta_NoteSemantics(t *testing.T) {
	m := &RequestMeta{}
	m.note("", "") // no-op
	if m.userID != "" || m.tenant != "" {
		t.Fatal("empty note must be a no-op")
	}
	m.note("u1", "t1")
	m.note("", "t2") // only tenant updates
	if m.userID != "u1" || m.tenant != "t2" {
		t.Fatalf("partial note must only update non-empty, got %q/%q", m.userID, m.tenant)
	}
	// absent holder = no panic, no-op
	noteRequestIdentity(httptest.NewRequest(http.MethodGet, "/", nil), "u", "t")
}
