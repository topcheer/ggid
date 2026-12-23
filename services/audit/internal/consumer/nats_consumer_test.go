package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/alerting"
	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// fakeMsg is a JetStream message as the consumer sees it.
type fakeMsg struct {
	data    []byte
	attempt uint64
	acked   bool
	nacked  bool
	delay   time.Duration
}

func (m *fakeMsg) Subject() string      { return "audit.events" }
func (m *fakeMsg) Reply() string        { return "" }
func (m *fakeMsg) Data() []byte         { return m.data }
func (m *fakeMsg) Headers() nats.Header { return nil }
func (m *fakeMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{NumDelivered: m.attempt}, nil
}
func (m *fakeMsg) Ack() error                         { m.acked = true; return nil }
func (m *fakeMsg) DoubleAck(context.Context) error    { m.acked = true; return nil }
func (m *fakeMsg) Nak() error                         { m.nacked = true; return nil }
func (m *fakeMsg) NakWithDelay(d time.Duration) error { m.nacked = true; m.delay = d; return nil }
func (m *fakeMsg) Term() error                        { return nil }
func (m *fakeMsg) TermWithReason(string) error        { return nil }
func (m *fakeMsg) InProgress() error                  { return nil }

// fakeEvents is the audit log: it stores, or refuses.
type fakeEvents struct {
	fail error
	n    int
	last *domain.AuditEvent
}

func (f *fakeEvents) Insert(_ context.Context, e *domain.AuditEvent) error {
	if f.fail != nil {
		return f.fail
	}
	f.n++
	stored := *e
	f.last = &stored
	return nil
}

// fakeKept is where events that could not be stored are kept.
type fakeKept struct {
	fail error
	rows []repository.DeadLetter
}

func (f *fakeKept) Store(_ context.Context, dl *repository.DeadLetter) error {
	if f.fail != nil {
		return f.fail
	}
	f.rows = append(f.rows, *dl)
	return nil
}

func (f *fakeKept) CountPending(context.Context) (int64, error) { return int64(len(f.rows)), nil }

// fakeNotifier records the alerts it is given.
type fakeNotifier struct {
	mu     sync.Mutex
	alerts []*alerting.Alert
}

func (f *fakeNotifier) Notify(_ context.Context, a *alerting.Alert, _ []alerting.AlertAction) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.alerts = append(f.alerts, a)
	return nil
}

func (f *fakeNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.alerts)
}

const anEvent = `{"tenant_id":"332f0d75-66df-48c5-8bb7-a50dc04e3962","actor_type":"user",` +
	`"actor_name":"someone@example.test","action":"user.login","result":"success","ip_address":"198.51.100.7"}`

func TestRetryDelayGrowsAndIsCapped(t *testing.T) {
	want := map[int]time.Duration{
		1: 2 * time.Second, 2: 10 * time.Second, 3: 50 * time.Second,
		4: 250 * time.Second, 5: 5 * time.Minute, 12: 5 * time.Minute,
	}
	for attempt, w := range want {
		if got := retryDelay(attempt); got != w {
			t.Errorf("attempt %d: delay %s, want %s", attempt, got, w)
		}
	}
}

func TestExhausted(t *testing.T) {
	limited := &EventConsumer{cfg: Config{MaxDeliver: 5}}
	for attempt := 1; attempt <= 4; attempt++ {
		if limited.exhausted(attempt) {
			t.Errorf("attempt %d of 5: not exhausted", attempt)
		}
	}
	if !limited.exhausted(5) || !limited.exhausted(6) {
		t.Error("attempt 5 of 5 or more: exhausted")
	}
	unlimited := &EventConsumer{cfg: Config{MaxDeliver: 0}}
	for attempt := 1; attempt <= 12; attempt++ {
		if unlimited.exhausted(attempt) {
			t.Errorf("no limit: attempt %d must not be exhausted", attempt)
		}
	}
}

func TestHandleStoresAndAcknowledges(t *testing.T) {
	ctx := context.Background()
	events := &fakeEvents{}
	c := &EventConsumer{cfg: Config{MaxDeliver: 5}, repo: events}
	msg := &fakeMsg{data: []byte(anEvent), attempt: 1}

	c.handle(ctx, msg)

	if !msg.acked || msg.nacked {
		t.Fatalf("a stored event is acknowledged: acked=%v nacked=%v", msg.acked, msg.nacked)
	}
	if events.n != 1 {
		t.Fatalf("stored %d events, want 1", events.n)
	}
	if events.last.IPAddress != "198.51.0.0" {
		t.Errorf("the stored event names the network, got %q", events.last.IPAddress)
	}
	st := c.IngestStatus(ctx)
	if st.StoredTotal != 1 || st.LastStoredAt == nil || st.DeadLetteredTotal != 0 || st.RetriedTotal != 0 {
		t.Errorf("tally after one stored event: %+v", st)
	}
}

func TestHandleRetriesWithAGrowingDelay(t *testing.T) {
	ctx := context.Background()
	c := &EventConsumer{cfg: Config{MaxDeliver: 5}, repo: &fakeEvents{fail: errors.New("database down")}}
	msg := &fakeMsg{data: []byte(anEvent), attempt: 2}

	c.handle(ctx, msg)

	if msg.acked || !msg.nacked {
		t.Fatalf("a failed event is not acknowledged: acked=%v nacked=%v", msg.acked, msg.nacked)
	}
	if msg.delay != 10*time.Second {
		t.Errorf("the second attempt is retried after %s, want 10s (it was immediate)", msg.delay)
	}
	if st := c.IngestStatus(ctx); st.RetriedTotal != 1 || st.DeadLetteredTotal != 0 {
		t.Errorf("tally after one failed attempt: %+v", st)
	}
}

func TestHandleKeepsAnEventNoDeliveryCanStore(t *testing.T) {
	ctx := context.Background()
	c := &EventConsumer{
		cfg:  Config{MaxDeliver: 5},
		repo: &fakeEvents{fail: errors.New(`invalid input syntax for type inet: "198.51.x.x"`)},
	}
	kept := &fakeKept{}
	c.deadLetters = kept
	msg := &fakeMsg{data: []byte(anEvent), attempt: 5}

	c.handle(ctx, msg)

	if !msg.acked || msg.nacked {
		t.Fatalf("a kept event is acknowledged: acked=%v nacked=%v", msg.acked, msg.nacked)
	}
	if len(kept.rows) != 1 {
		t.Fatalf("kept %d events, want 1", len(kept.rows))
	}
	row := kept.rows[0]
	if row.Attempts != 5 {
		t.Errorf("attempts recorded %d, want 5", row.Attempts)
	}
	if !strings.Contains(row.Error, "invalid input syntax") {
		t.Errorf("the error kept is %q", row.Error)
	}
	if row.TenantID == nil || *row.TenantID != uuid.MustParse("332f0d75-66df-48c5-8bb7-a50dc04e3962") {
		t.Errorf("tenant of the kept event: %v", row.TenantID)
	}

	// What is kept is the event as it would have been stored: masked.
	var keptEvent domain.AuditEvent
	if err := json.Unmarshal(row.Payload, &keptEvent); err != nil {
		t.Fatalf("the kept payload is not an event: %v", err)
	}
	if keptEvent.IPAddress != "198.51.0.0" {
		t.Errorf("kept address %q, want the network 198.51.0.0", keptEvent.IPAddress)
	}
	if keptEvent.ActorName == "someone@example.test" {
		t.Error("the kept event holds the e-mail address as it was")
	}
	if keptEvent.Action != "user.login" {
		t.Errorf("kept action %q", keptEvent.Action)
	}

	st := c.IngestStatus(ctx)
	if st.DeadLetteredTotal != 1 || st.StoredTotal != 0 || st.PendingDeadLetters != 1 {
		t.Errorf("tally after one kept event: %+v", st)
	}
	if st.LastError == "" || st.LastErrorAt == nil {
		t.Errorf("the tally does not say what went wrong: %+v", st)
	}
}

func TestHandleKeepsBytesThatAreNotAnEvent(t *testing.T) {
	ctx := context.Background()
	kept := &fakeKept{}
	c := &EventConsumer{cfg: Config{MaxDeliver: 5}, repo: &fakeEvents{}, deadLetters: kept}
	msg := &fakeMsg{data: []byte("not an event"), attempt: 1}

	c.handle(ctx, msg)

	if !msg.acked || msg.nacked {
		t.Fatalf("bytes that are not an event are acknowledged once kept: acked=%v nacked=%v", msg.acked, msg.nacked)
	}
	if len(kept.rows) != 1 {
		t.Fatalf("kept %d, want 1", len(kept.rows))
	}
	if string(kept.rows[0].Payload) != "not an event" {
		t.Errorf("kept %q, want the bytes as received", kept.rows[0].Payload)
	}
	if !strings.Contains(kept.rows[0].Error, "not an audit event") {
		t.Errorf("the error kept is %q", kept.rows[0].Error)
	}
	// They were kept on the first delivery: no retry can turn them into an event.
	if kept.rows[0].Attempts != 1 {
		t.Errorf("attempts recorded %d, want 1", kept.rows[0].Attempts)
	}
}

func TestHandleWithoutSomewhereToKeepLeavesTheMessageForRedelivery(t *testing.T) {
	ctx := context.Background()
	failing := errors.New("database down")

	// No store at all.
	c := &EventConsumer{cfg: Config{MaxDeliver: 5}, repo: &fakeEvents{fail: failing}}
	msg := &fakeMsg{data: []byte("not an event"), attempt: 1}
	c.handle(ctx, msg)
	if msg.acked || !msg.nacked {
		t.Fatalf("an event that could not be kept is not acknowledged: acked=%v nacked=%v", msg.acked, msg.nacked)
	}
	if st := c.IngestStatus(ctx); st.UnkeptTotal != 1 || st.DeadLetteredTotal != 0 {
		t.Errorf("tally after an event that could not be kept: %+v", st)
	}

	// A store that refuses.
	c = &EventConsumer{cfg: Config{MaxDeliver: 5}, repo: &fakeEvents{fail: failing}, deadLetters: &fakeKept{fail: failing}}
	msg = &fakeMsg{data: []byte(anEvent), attempt: 5}
	c.handle(ctx, msg)
	if msg.acked || !msg.nacked {
		t.Fatalf("an event the store refused is not acknowledged: acked=%v nacked=%v", msg.acked, msg.nacked)
	}
	if st := c.IngestStatus(ctx); st.UnkeptTotal != 1 || st.DeadLetteredTotal != 0 {
		t.Errorf("tally after an event the store refused: %+v", st)
	}
}

func TestTheNotifierIsToldOnceAMinuteAtMost(t *testing.T) {
	ctx := context.Background()
	n := &fakeNotifier{}
	c := &EventConsumer{
		cfg:         Config{MaxDeliver: 5},
		repo:        &fakeEvents{},
		deadLetters: &fakeKept{},
		notifier:    n,
	}
	for i := 0; i < 5; i++ {
		c.handle(ctx, &fakeMsg{data: []byte("not an event"), attempt: 1})
	}

	deadline := time.Now().Add(2 * time.Second)
	for n.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // later notifications, if any, would have landed

	if got := n.count(); got != 1 {
		t.Fatalf("%d alerts for five kept events in one run, want 1", got)
	}
	n.mu.Lock()
	first := n.alerts[0]
	n.mu.Unlock()
	if first.RuleID != "audit.event_not_stored" {
		t.Errorf("alert rule id %q", first.RuleID)
	}
	if c.IngestStatus(ctx).DeadLetteredTotal != 5 {
		t.Error("five events were kept, whether or not they were all reported")
	}
}
