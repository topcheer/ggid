package httpserver

// (#464 family, R83) policy-side janitor pin: StartJITExpiryJanitor gained
// per-tick recover (the #464 canon - an entry-level defer recover() still
// exits the goroutine on the first panic, silently stopping expired-JIT
// marking and binding reclamation until process restart). The janitorTick
// seam keeps the panic path injectable: a panicking ListExpired must be
// recovered inside the tick (loop survives), and a normal tick must run
// through. This is the sibling of the audit nats_consumer fix and the
// gateway cleanupLoop family (janitor_recover_r464_r61_test.go).

import (
	"context"
	"errors"
	"testing"

	"github.com/ggid/ggid/services/policy/internal/repository"
)

// r464JanitorStore panics, errors, or returns on ListExpired, counting calls.
type r464JanitorStore struct {
	*fakeJITStore
	panicOnList bool
	listErr     error
	listCalls   int
}

func (f *r464JanitorStore) ListExpired(_ context.Context) ([]*repository.JITRequest, error) {
	f.listCalls++
	if f.panicOnList {
		panic("simulated pool panic in ListExpired")
	}
	return nil, f.listErr
}

func r464Server(store *r464JanitorStore) *HTTPServer {
	s := &HTTPServer{}
	s.jitRepo = store
	return s
}

// Panic leg: the tick recovers instead of propagating - with an entry-level
// recover this panic would kill the janitor goroutine permanently.
func TestJanitorTick_PanicRecovered_R464(t *testing.T) {
	store := &r464JanitorStore{fakeJITStore: &fakeJITStore{status: "active"}, panicOnList: true}
	s := r464Server(store)

	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("janitorTick must recover the panicking sweep (loop would die), got panic: %v", rec)
		}
	}()
	janitorTick(s, context.Background()) // must return normally
	if store.listCalls != 1 {
		t.Fatalf("the sweep must have run once, got %d", store.listCalls)
	}
}

// Normal leg: the tick runs through and reaches the store.
func TestJanitorTick_NormalPath_R464(t *testing.T) {
	store := &r464JanitorStore{fakeJITStore: &fakeJITStore{status: "active"}}
	s := r464Server(store)
	janitorTick(s, context.Background())
	if store.listCalls != 1 {
		t.Fatalf("normal tick must call ListExpired once, got %d", store.listCalls)
	}
}

// ListExpired ERROR leg (distinct from panic): the sweep returns early
// (log-and-skip at cleanupExpiredJIT), no crash, no per-item processing.
func TestJanitorTick_ListErrorSkips_R464(t *testing.T) {
	store := &r464JanitorStore{fakeJITStore: &fakeJITStore{status: "active"}, listErr: errors.New("db down")}
	s := r464Server(store)
	janitorTick(s, context.Background()) // must not panic
	if store.listCalls != 1 {
		t.Fatalf("the erroring sweep must still be attempted once, got %d", store.listCalls)
	}
}
