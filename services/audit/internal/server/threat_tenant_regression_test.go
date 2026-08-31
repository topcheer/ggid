package httpserver

// (#84 R38) Regression: threat-feed SSE and aggregation handlers must derive
// the tenant from the gateway-injected X-Tenant-ID header (fail-closed 403),
// never from the client-supplied tenant_id query parameter - a no-tenant JWT
// skipped the gateway rewrite and direct :8072 access bypassed it entirely.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestThreatFeedStream_RequiresTenantHeader(t *testing.T) {
	srv := newTestServer(nil, nil)

	// No header at all: 403, even though tenant_id query is supplied.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/threat-feed/stream?tenant_id="+testTenantID.String(), nil)
	rr := httptest.NewRecorder()
	srv.handleThreatFeedStream(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("no X-Tenant-ID: got %d want 403 (#84)", rr.Code)
	}

	// Garbage header: 403.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/threat-feed/stream", nil)
	req.Header.Set("X-Tenant-ID", "not-a-uuid")
	rr = httptest.NewRecorder()
	srv.handleThreatFeedStream(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("garbage X-Tenant-ID: got %d want 403 (#84)", rr.Code)
	}
}

func TestThreatFeedStream_ValidHeaderStreamsAndIgnoresQueryParam(t *testing.T) {
	srv := newTestServer(nil, nil)

	// Attacker tries to stream ANOTHER tenant via query param; header wins.
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/threat-feed/stream?tenant_id=99999999-9999-9999-9999-999999999999", nil).WithContext(ctx)
	req.Header.Set("X-Tenant-ID", testTenantID.String())
	rr := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.handleThreatFeedStream(rr, req)
	}()
	// Let the handler write SSE headers + connected event, then cancel.
	deadline := time.After(3 * time.Second)
	for {
		if strings.Contains(rr.Body.String(), "connected") {
			break
		}
		select {
		case <-deadline:
			t.Fatal("handler never sent connected event")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	cancel()
	<-done

	if rr.Code != http.StatusOK {
		t.Fatalf("valid header: got %d want 200 (#84)", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type: %q", ct)
	}
}

func TestAggregations_RequiresTenantHeader(t *testing.T) {
	srv := newTestServer(nil, nil)

	// Query param alone (the old source of truth) must now 403.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/aggregations?tenant_id="+testTenantID.String(), nil)
	rr := httptest.NewRecorder()
	srv.handleAggregations(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("no X-Tenant-ID: got %d want 403 (#84)", rr.Code)
	}

	// Header works.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/aggregations", nil)
	req.Header.Set("X-Tenant-ID", testTenantID.String())
	rr = httptest.NewRecorder()
	srv.handleAggregations(rr, req)
	if rr.Code == http.StatusForbidden {
		t.Fatalf("valid X-Tenant-ID got 403 (#84)")
	}
}
