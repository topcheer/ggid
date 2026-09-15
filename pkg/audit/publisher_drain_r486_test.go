package audit

// (R486 sa-63 NEW-2) pin: PublishAsync must never win the send leg against a
// closed done channel when the buffer has space. The old single select had
// both cases ready post-Close and picked randomly - ~50% of late events
// landed in a buffer the worker's drain loop had already abandoned, i.e.
// silently lost. The priority done-check makes the drop deterministic.

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

type r486FakeJS struct {
	jetstream.JetStream // embeds nil; only Publish is expected
}

func (f *r486FakeJS) Publish(_ context.Context, _ string, _ []byte, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return &jetstream.PubAck{}, nil
}

func TestPublishAsyncShutdownPriorityDrop_R486(t *testing.T) {
	done := make(chan struct{})
	close(done) // simulate post-Close: worker drain already exited
	p := &Publisher{
		js:      &r486FakeJS{},
		ch:      make(chan []byte, 4), // buffer HAS space -> both legs ready
		done:    done,
		drained: make(chan struct{}),
	}
	ev := NewEvent("user.login", "failure", uuid.New(), uuid.Nil)
	// Call many times: pre-fix this coin-flipped into the buffer ~50% of
	// the time; post-fix every call must take the priority drop path.
	for i := 0; i < 32; i++ {
		p.PublishAsync(ev)
	}
	if n := len(p.ch); n != 0 {
		t.Fatalf("post-shutdown PublishAsync must drop, not buffer: %d events landed in ch", n)
	}
}

func TestPublishAsyncFullBufferNonBlocking_R486(t *testing.T) {
	p := &Publisher{
		js:      &r486FakeJS{},
		ch:      make(chan []byte, 1), // cap 1
		done:    make(chan struct{}),
		drained: make(chan struct{}),
	}
	p.ch <- []byte("x") // full
	ev := NewEvent("user.login", "failure", uuid.New(), uuid.Nil)
	doneCh := make(chan struct{})
	go func() {
		p.PublishAsync(ev) // must hit the full-drop default, never block
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("PublishAsync blocked on a full buffer - the non-blocking contract broke")
	}
}
