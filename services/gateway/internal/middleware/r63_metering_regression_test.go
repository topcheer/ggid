package middleware

// (#146 R63) Regressions for the metering flush delivery contract: the
// audit usage ingest deliberately answers 503 so the gateway can
// re-buffer; flush must requeue on transport error AND on any 4xx/5xx,
// bounded by MaxBufferSize (oldest dropped), and drain on success.

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestMeteringFlush_RequeuesOn503AndDrainsOn200(t *testing.T) {
	// flush() signs the internal request via ggmw.LoadInternalSecrets,
	// which fatals outside test/dev environments.
	t.Setenv("GGID_ENV", "test")

	var mu sync.Mutex
	status := http.StatusServiceUnavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		w.WriteHeader(status)
		mu.Unlock()
	}))
	defer srv.Close()

	agg := &usageAggregator{
		buffer: []usageRecord{
			{TenantID: "t1", Path: "/a"},
			{TenantID: "t1", Path: "/b"},
		},
		config: MeteringConfig{
			AuditURL:      srv.URL,
			MaxBufferSize: 100,
		},
		client: srv.Client(),
		stopCh: make(chan struct{}),
	}

	// 503 from audit -> batch must be requeued, not dropped.
	agg.flush()
	if len(agg.buffer) != 2 {
		t.Fatalf("503 must requeue the batch: buffer len=%d want 2 (#146 R63)", len(agg.buffer))
	}

	// Sustained outage with overflow: requeue is capped at MaxBufferSize
	// (trim keeps the undelivered batch at the front, drops the newest
	// tail) instead of growing without bound.
	small := &usageAggregator{
		buffer: []usageRecord{{TenantID: "t1", Path: "/a"}},
		config: MeteringConfig{AuditURL: srv.URL, MaxBufferSize: 2},
		client: srv.Client(),
		stopCh: make(chan struct{}),
	}
	small.requeue([]usageRecord{{Path: "/new1"}, {Path: "/new2"}})
	if len(small.buffer) != 2 {
		t.Fatalf("requeue must cap at MaxBufferSize: len=%d want 2", len(small.buffer))
	}
	if small.buffer[0].Path != "/new1" {
		t.Fatalf("requeue order broken: first=%q", small.buffer[0].Path)
	}

	// Success drains the buffer.
	mu.Lock()
	status = http.StatusOK
	mu.Unlock()
	agg.flush()
	if len(agg.buffer) != 0 {
		t.Fatalf("200 must drain the buffer: len=%d want 0", len(agg.buffer))
	}
}
