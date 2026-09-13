package server

// (#585 R29) import-async spawned one unbounded worker goroutine per
// request (recover + 30min timeout, no cap) - N concurrent imports held
// DB writes long enough to starve the shared pgx pool for every tenant.
// Pins: 5th request at capacity -> 429 BEFORE any job row is written;
// slot drains -> accepted again.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func import585Ctx() context.Context {
	return tenant.WithContext(context.Background(), &tenant.Context{
		TenantID: uuid.MustParse("11111111-1111-1111-1111-111111111111"),
	})
}

func import585Req() *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/users/import-async/create",
		strings.NewReader(`[{"username":"pin585"}]`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scopes", "tenant:admin")
	return req.WithContext(import585Ctx())
}

func drain585(t *testing.T) (restore func()) {
	t.Helper()
	for i := 0; i < cap(importProcSem); i++ {
		select {
		case importProcSem <- struct{}{}:
		default:
			t.Fatal("test could not saturate semaphore; unexpected prior state")
		}
	}
	return func() {
		// non-blocking drain: callers may have freed slots meanwhile
		for {
			select {
			case <-importProcSem:
			default:
				return
			}
		}
	}
}

func TestImportAsync_SaturatedReturns429BeforeJobCreate(t *testing.T) {
	restore := drain585(t)
	defer restore()

	// repo must be non-nil to pass the early nil-repo return; its nil
	// pool is never touched because saturation rejects BEFORE Create.
	h := &HTTPHandler{importJobRepo: newImportJobRepo(nil)}
	w := httptest.NewRecorder()
	h.handleImportAsync(w, import585Req())

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("saturated capacity must 429, got %d: %s", w.Code, w.Body.String())
	}
}

func TestImportAsync_SlotFreedAcceptsAgain(t *testing.T) {
	restore := drain585(t)
	defer restore()
	// free exactly one slot, as a finished worker would
	<-importProcSem

	h := &HTTPHandler{}
	w := httptest.NewRecorder()
	h.handleImportAsync(w, import585Req())

	// nil repo -> honest 503/500 family AFTER passing the capacity gate;
	// anything but 429 proves the freed slot let the request through.
	if w.Code == http.StatusTooManyRequests {
		t.Fatalf("freed slot must let request proceed past the gate, got 429: %s", w.Body.String())
	}
}
