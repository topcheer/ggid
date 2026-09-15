// Package audit provides a lightweight NATS publisher for audit events.
// Any service can use this to publish audit events to the NATS JetStream
// audit stream, which the Audit Service consumes and persists to the database.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Default stream and subject names. These must match the Audit Service consumer.
const (
	DefaultStreamName  = "AUDIT"
	DefaultSubjectName = "audit.events"
)

// Event is the audit event message published to NATS.
// It maps directly to the AuditEvent domain model in the Audit Service.
type Event struct {
	ID           uuid.UUID      `json:"id"`
	TenantID     uuid.UUID      `json:"tenant_id"`
	ActorType    string         `json:"actor_type"` // user | api_key | system | anonymous
	ActorID      uuid.UUID      `json:"actor_id"`
	ActorName    string         `json:"actor_name"`
	Action       string         `json:"action"` // e.g. "user.login", "role.assign"
	ResourceType string         `json:"resource_type"`
	ResourceID   uuid.UUID      `json:"resource_id"`
	ResourceName string         `json:"resource_name"`
	Result       string         `json:"result"` // success | failure | denied
	IPAddress    string         `json:"ip_address"`
	UserAgent    string         `json:"user_agent"`
	RequestID    string         `json:"request_id"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
}

// Publisher publishes audit events to NATS JetStream.
type Publisher struct {
	nc        *nats.Conn
	js        jetstream.JetStream
	stream    string
	subject   string
	ch        chan []byte
	done      chan struct{}
	drained   chan struct{}
	closeOnce sync.Once
}

// NewPublisher creates a new audit event publisher connected to NATS.
// It ensures the audit stream exists (creates if missing).
func NewPublisher(ctx context.Context, natsURL string) (*Publisher, error) {
	nc, err := nats.Connect(natsURL,
		nats.Name("ggid-audit-publisher"),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("connect to NATS: %w", err)
	}

	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("create JetStream context: %w", err)
	}

	// Ensure the audit stream exists.
	_, err = js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:      DefaultStreamName,
		Subjects:  []string{DefaultSubjectName},
		Retention: jetstream.LimitsPolicy,
		Storage:   jetstream.FileStorage,
		MaxAge:    72 * time.Hour,
	})
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("ensure audit stream: %w", err)
	}

	p := &Publisher{
		nc:      nc,
		js:      js,
		stream:  DefaultStreamName,
		subject: DefaultSubjectName,
		ch:      make(chan []byte, 1024),
		done:    make(chan struct{}),
		drained: make(chan struct{}),
	}
	go p.startWorker()
	return p, nil
}

// Publish publishes a single audit event to NATS.
// The event is marshalled to JSON and published asynchronously.
// If publishing fails, the error is returned but the event is not retried.
func (p *Publisher) Publish(ctx context.Context, event Event) error {
	if event.ID == uuid.Nil {
		event.ID = uuid.New()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now()
	}

	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal audit event: %w", err)
	}

	_, err = p.js.Publish(ctx, p.subject, data)
	if err != nil {
		return fmt.Errorf("publish audit event: %w", err)
	}
	return nil
}

// PublishAsync publishes an audit event without blocking the caller.
// Events are buffered in a channel and published by a background worker.
// If the buffer is full, the event is dropped (best-effort audit).
func (p *Publisher) PublishAsync(event Event) {
	if p.js == nil || p.ch == nil {
		return
	}
	if event.ID == uuid.Nil {
		event.ID = uuid.New()
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now()
	}

	data, err := json.Marshal(event)
	if err != nil {
		return
	}

	// (R486 sa-63 NEW-2) two-phase priority check: when Close() has fired
	// AND the buffer has space, both cases below are ready and Go picks
	// randomly - a winning send landed in the buffer AFTER the worker's
	// drain loop had already exited, silently losing the event. Check
	// done FIRST; the residual window (done closes right after this
	// check) is covered by the worker's 50ms drain retry.
	select {
	case <-p.done:
		slog.Warn("audit: event published during shutdown, dropped")
		return
	default:
	}
	select {
	case p.ch <- data:
	case <-p.done:
		// Shutting down: publisher worker is draining; a late send would
		// be lost silently after Close() returns (#143 R58).
		slog.Warn("audit: event published during shutdown, dropped")
	default:
		// Channel full - drop event (best-effort audit, don't block).
		slog.Warn("audit: event buffer full, dropping event")
	}
}

// startWorker consumes events from the channel and publishes to NATS.
// Restarts once after panic to avoid silent audit loss.
func (p *Publisher) startWorker() {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("audit publisher worker panic recovered — restarting", "panic", r)
			go p.startWorkerNoRestart()
		}
	}()
	p.workerLoop()
}

// startWorkerNoRestart runs the worker without auto-restart on panic.
func (p *Publisher) startWorkerNoRestart() {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("audit publisher worker second panic — giving up", "panic", r)
		}
	}()
	p.workerLoop()
}

// publishWithRetry publishes one event with a bounded backoff (#143 R58).
// A single transient NATS blip used to permanently drop the event
// (warn-and-forget); the SIEM forwarder's retry pattern is mirrored here.
func (p *Publisher) publishWithRetry(data []byte, fastFail bool) {
	if fastFail {
		// Shutdown drain: the NATS conn is already closing - one attempt,
		// no backoff, so draining 1024 buffered events stays fast.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := p.js.Publish(ctx, p.subject, data)
		cancel()
		if err != nil {
			slog.Warn("audit: publish during shutdown drain failed", "error", err)
		}
		return
	}
	backoffs := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}
	var err error
	for attempt := 0; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err = p.js.Publish(ctx, p.subject, data)
		cancel()
		if err == nil {
			return
		}
		if attempt >= len(backoffs) {
			slog.Error("audit: publish failed after retries, event lost",
				"error", err, "attempts", attempt+1)
			return
		}
		select {
		case <-time.After(backoffs[attempt]):
		case <-p.done:
			slog.Warn("audit: publish retry interrupted by shutdown, event lost", "error", err)
			return
		}
	}
}

// workerLoop is the core publish loop shared by startWorker and startWorkerNoRestart.
// On shutdown it drains the remaining buffered events (#143 R58) - Close
// used to abandon up to 1024 queued events on the channel.
func (p *Publisher) workerLoop() {
	defer func() {
		// Worker fully exited (drain complete if shutdown) - release Close.
		select {
		case <-p.drained:
		default:
			close(p.drained)
		}
	}()
	for {
		select {
		case data := <-p.ch:
			p.publishWithRetry(data, false)
		case <-p.done:
			// Drain whatever is already buffered (bounded by channel
			// capacity) before exiting; fresh sends stop because Publish
			// selects on done below.
			for {
				select {
				case data := <-p.ch:
					p.publishWithRetry(data, true)
				default:
					// (R486 sa-63 NEW-2) a PublishAsync that raced the done
					// check above can still land in the buffer between this
					// default and the worker exit - re-check once after a
					// short grace period before abandoning the queue.
					time.Sleep(50 * time.Millisecond)
					select {
					case data := <-p.ch:
						p.publishWithRetry(data, true)
						continue
					default:
						return
					}
				}
			}
		}
	}
}

// Close stops the worker, waits (bounded) for it to drain the buffered
// events, then closes the underlying NATS connection (#143 sa-149
// follow-up: nc.Close used to race the drain, so shutdown publishes hit
// a closed connection and the drain's delivery value was near zero).
func (p *Publisher) Close() {
	p.closeOnce.Do(func() {
		if p.done != nil {
			close(p.done)
		}
		// Give the worker up to 5s to flush what is already buffered;
		// each drain publish is a single fast attempt, so this is a
		// ceiling, not a fixed delay.
		select {
		case <-p.drained:
		case <-time.After(5 * time.Second):
			slog.Warn("audit: publisher drain timed out")
		}
		if p.nc != nil {
			p.nc.Close()
		}
	})
}

// NewEvent is a convenience function to create an audit event with defaults.
func NewEvent(action string, result string, tenantID uuid.UUID, actorID uuid.UUID) Event {
	return Event{
		TenantID:  tenantID,
		ActorType: "user",
		ActorID:   actorID,
		Action:    action,
		Result:    result,
		CreatedAt: time.Now(),
	}
}
