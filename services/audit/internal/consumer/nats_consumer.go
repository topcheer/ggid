// Package consumer provides the NATS JetStream consumer for audit events.
package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/ggid/ggid/services/audit/internal/alerting"
	"github.com/ggid/ggid/services/audit/internal/detection"
	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/nats-io/nats.go/jetstream"
)

// sessionRevokeEvent is the NATS message published to ggid.session.revoke.
// The auth service subscriber consumes this to trigger SessionRevocationManager.RevokeUser.
type sessionRevokeEvent struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	Reason   string `json:"reason"`
}

// Config holds NATS connection parameters.
type Config struct {
	URL        string
	StreamName string
	Subject    string
	Consumer   string
	MaxDeliver int
	BatchSize  int
}

// eventStore writes an audit event. *repository.AuditRepository is the one.
type eventStore interface {
	Insert(ctx context.Context, e *domain.AuditEvent) error
}

// deadLetterStore keeps an event that no delivery could store, and says how
// many are waiting. *repository.DeadLetterRepository is the one.
type deadLetterStore interface {
	Store(ctx context.Context, dl *repository.DeadLetter) error
	CountPending(ctx context.Context) (int64, error)
}

// EventConsumer subscribes to audit events from NATS JetStream and persists them.
type EventConsumer struct {
	nc     *nats.Conn
	js     jetstream.JetStream
	repo   eventStore
	engine *detection.Engine
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc

	// deadLetters keeps an event that no delivery could store; nil means
	// such an event is left unacknowledged instead of being dropped.
	deadLetters deadLetterStore
	notifier    alerting.Notifier

	mu         sync.Mutex
	stats      IngestStats
	lastNotify time.Time
}

// New creates a new NATS consumer.
func New(parentCtx context.Context, cfg Config, repo *repository.AuditRepository) (*EventConsumer, error) {
	nc, err := nats.Connect(cfg.URL,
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

	ctx, cancel := context.WithCancel(parentCtx)

	return &EventConsumer{
		nc:     nc,
		js:     js,
		repo:   repo,
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
	}, nil
}

// ensureStream creates or updates the audit events stream.
func (c *EventConsumer) ensureStream(ctx context.Context) error {
	_, err := c.js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:      c.cfg.StreamName,
		Subjects:  []string{c.cfg.Subject},
		Retention: jetstream.LimitsPolicy,
		Storage:   jetstream.FileStorage,
		MaxAge:    72 * time.Hour,
		MaxBytes:  1 << 30, // 1 GB
		Replicas:  1,
	})
	return err
}

// Start begins consuming audit events from JetStream.
func (c *EventConsumer) Start() error {
	ctx := c.ctx

	if err := c.ensureStream(ctx); err != nil {
		return fmt.Errorf("ensure stream: %w", err)
	}

	cons, err := c.js.CreateOrUpdateConsumer(ctx, c.cfg.StreamName, jetstream.ConsumerConfig{
		Name:          c.cfg.Consumer,
		Durable:       c.cfg.Consumer,
		FilterSubject: c.cfg.Subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		MaxDeliver:    c.cfg.MaxDeliver,
	})
	if err != nil {
		return fmt.Errorf("create consumer: %w", err)
	}

	batchSize := c.cfg.BatchSize
	if batchSize <= 0 {
		batchSize = 10
	}

	// Start consuming in a goroutine.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("Audit Consumer: panic in consumer goroutine", "error", r)
			}
		}()
		slog.Info("Audit Consumer: consuming", "subject", c.cfg.Subject, "consumer", c.cfg.Consumer)

		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			// (#594 A3 R32) per-tick recover: the top-level recover below
			// only logged-and-returned - a panic in FetchNoWait or the batch
			// iteration machinery (both OUTSIDE the per-message recover)
			// silently ended audit ingestion while HTTP kept serving.
			// #464 R258 precedent: survive the tick, bounded backoff.
			func() {
				defer func() {
					if p := recover(); p != nil {
						slog.Error("Audit Consumer: panic in fetch/iterate tick", "panic", p)
						time.Sleep(time.Second)
					}
				}()
				batch, err := cons.FetchNoWait(batchSize)
				if err != nil {
					if errors.Is(err, jetstream.ErrNoMessages) {
						time.Sleep(500 * time.Millisecond)
						return
					}
					slog.Error("Audit Consumer: fetch error", "error", err)
					time.Sleep(time.Second)
					return
				}

				for msg := range batch.Messages() {
					// SECURITY: per-message recover prevents a single malformed
					// audit event from killing the entire consumer goroutine.
					func() {
						defer func() {
							if p := recover(); p != nil {
								slog.Error("Audit Consumer: panic processing message", "panic", p)
							}
						}()
						c.handle(ctx, msg)
					}()
				}
			}()
		}
	}()

	return nil
}

var (
	// errUndecodable marks bytes that are not an audit event: no delivery
	// can store them.
	errUndecodable = errors.New("not an audit event")
	// errNoDeadLetterStore is returned when there is nowhere to keep an event.
	errNoDeadLetterStore = errors.New("no dead letter store configured")
)

// handle stores one event and settles its message.
//
// An event that fails to store is not given up on at once: it is redelivered
// after a growing delay, so a short database blip costs attempts but not
// events. When no delivery left can store it, or its bytes are not an event at
// all, it is kept in audit_dead_letters and the message is acknowledged, so it
// is neither retried forever nor dropped in silence. Until now a failed event
// was redelivered immediately, spent its deliveries in about a second, and was
// never seen again.
func (c *EventConsumer) handle(ctx context.Context, msg jetstream.Msg) {
	attempt := deliveryNumber(msg)
	err := c.processMessage(ctx, msg)
	switch {
	case err == nil:
		_ = msg.Ack()
		c.tally(func(s *IngestStats) {
			s.StoredTotal++
			now := time.Now()
			s.LastStoredAt = &now
		})
	case errors.Is(err, errUndecodable) || c.exhausted(attempt):
		if keepErr := c.keep(ctx, msg, attempt, err); keepErr != nil {
			// Not kept. Leave the message unacknowledged: it is redelivered
			// while its budget lasts, and after that it stays visible in the
			// consumer as awaiting acknowledgement.
			slog.Error("Audit Consumer: event not stored and not kept - left for redelivery",
				"error", err, "keep_error", keepErr)
			c.tally(func(s *IngestStats) {
				s.UnkeptTotal++
				s.LastError = err.Error()
				now := time.Now()
				s.LastErrorAt = &now
			})
			_ = msg.Nak()
			return
		}
		_ = msg.Ack()
	default:
		slog.Warn("Audit Consumer: event not stored, will be retried",
			"error", err, "attempt", attempt, "in", retryDelay(attempt).String())
		c.tally(func(s *IngestStats) {
			s.RetriedTotal++
			s.LastError = err.Error()
			now := time.Now()
			s.LastErrorAt = &now
		})
		_ = msg.NakWithDelay(retryDelay(attempt))
	}
}

// deliveryNumber is the 1-based number of this delivery.
func deliveryNumber(msg jetstream.Msg) int {
	meta, err := msg.Metadata()
	if err != nil || meta.NumDelivered < 1 {
		return 1
	}
	return int(meta.NumDelivered)
}

// exhausted reports whether this was the last delivery the configuration
// allows. A MaxDeliver of 0 or less means no limit: nothing is given up on.
func (c *EventConsumer) exhausted(attempt int) bool {
	return c.cfg.MaxDeliver > 0 && attempt >= c.cfg.MaxDeliver
}

// retryDelay is how long to wait before the next attempt: 2s, 10s, 50s, 250s,
// then five minutes.
func retryDelay(attempt int) time.Duration {
	const capDelay = 5 * time.Minute
	d := 2 * time.Second
	for i := 1; i < attempt && d < capDelay; i++ {
		d *= 5
	}
	if d > capDelay {
		return capDelay
	}
	return d
}

// keep stores the event where it is not lost, and says so.
func (c *EventConsumer) keep(ctx context.Context, msg jetstream.Msg, attempt int, cause error) error {
	if c.deadLetters == nil {
		return errNoDeadLetterStore
	}
	dl := &repository.DeadLetter{
		Subject:  msg.Subject(),
		Error:    cause.Error(),
		Attempts: attempt,
		Payload:  msg.Data(),
	}
	// What is kept is what would have been stored: masked the same way.
	// Bytes that are not an event are kept as they are.
	if event, err := c.decode(msg); err == nil {
		if raw, err := json.Marshal(event); err == nil {
			dl.Payload = raw
			if event.TenantID != uuid.Nil {
				id := event.TenantID
				dl.TenantID = &id
			}
		}
	}
	if meta, err := msg.Metadata(); err == nil && meta.Sequence.Stream <= math.MaxInt64 {
		dl.StreamSequence = int64(meta.Sequence.Stream)
	}
	if err := c.deadLetters.Store(ctx, dl); err != nil {
		return err
	}
	c.tally(func(s *IngestStats) {
		s.DeadLetteredTotal++
		s.LastError = cause.Error()
		now := time.Now()
		s.LastErrorAt = &now
	})
	slog.Error("Audit Consumer: event could not be stored and is kept in audit_dead_letters",
		"error", cause, "attempts", attempt, "stream_sequence", dl.StreamSequence, "tenant_id", dl.TenantID)
	c.notifyKept(attempt, cause)
	return nil
}

// notifyKept tells whoever is configured to listen, at most once a minute: a
// run of events that cannot be stored is one piece of news, not a thousand.
func (c *EventConsumer) notifyKept(attempt int, cause error) {
	if c.notifier == nil {
		return
	}
	c.mu.Lock()
	if !c.lastNotify.IsZero() && time.Since(c.lastNotify) < time.Minute {
		c.mu.Unlock()
		return
	}
	c.lastNotify = time.Now()
	total := c.stats.DeadLetteredTotal
	c.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		alert := &alerting.Alert{
			RuleID:   "audit.event_not_stored",
			RuleName: "An audit event could not be stored and is kept in audit_dead_letters",
			Trigger:  fmt.Sprintf("attempt %d: %s", attempt, cause.Error()),
			Count:    int(total),
			FiredAt:  time.Now(),
		}
		if err := c.notifier.Notify(ctx, alert, nil); err != nil {
			slog.Error("Audit Consumer: could not deliver the alert about a kept event", "error", err)
		}
	}()
}

// IngestStats counts what the consumer did with the events it received, since
// it started.
type IngestStats struct {
	StoredTotal       int64      `json:"stored_total"`
	RetriedTotal      int64      `json:"retried_total"`
	DeadLetteredTotal int64      `json:"dead_lettered_total"`
	UnkeptTotal       int64      `json:"unkept_total"`
	LastError         string     `json:"last_error,omitempty"`
	LastErrorAt       *time.Time `json:"last_error_at,omitempty"`
	LastStoredAt      *time.Time `json:"last_stored_at,omitempty"`
}

// IngestStatus is what the service reports about storing events: the tally
// since it started, and how many kept events are still waiting to be put into
// the audit log. It is in the body of /readyz, which keeps answering 200: the
// query API is up whether or not events are being stored, and an operator has
// to be able to tell the two apart.
type IngestStatus struct {
	IngestStats
	PendingDeadLetters int64 `json:"pending_dead_letters"` // kept and not replayed; -1 when it could not be read
}

// IngestStatus returns the tally, and how many kept events are still waiting.
func (c *EventConsumer) IngestStatus(ctx context.Context) IngestStatus {
	c.mu.Lock()
	s := c.stats
	c.mu.Unlock()
	status := IngestStatus{IngestStats: s, PendingDeadLetters: -1}
	if c.deadLetters != nil {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if n, err := c.deadLetters.CountPending(ctx); err == nil {
			status.PendingDeadLetters = n
		}
	}
	return status
}

func (c *EventConsumer) tally(f func(*IngestStats)) {
	c.mu.Lock()
	f(&c.stats)
	c.mu.Unlock()
}

// SetDeadLetterStore is where an event that no delivery could store is kept.
// Without one, such an event is left unacknowledged instead of being dropped.
func (c *EventConsumer) SetDeadLetterStore(dl *repository.DeadLetterRepository) {
	c.deadLetters = dl
}

// SetNotifier is told when an event is kept. It may be nil.
func (c *EventConsumer) SetNotifier(n alerting.Notifier) {
	c.notifier = n
}

// decode returns the event as it is stored, or an error wrapping errUndecodable.
func (c *EventConsumer) decode(msg jetstream.Msg) (*domain.AuditEvent, error) {
	var event domain.AuditEvent
	if err := json.Unmarshal(msg.Data(), &event); err != nil {
		return nil, fmt.Errorf("%w: %w", errUndecodable, err)
	}

	// Defensive: default ActorType to "user" if empty — DB enum rejects "".
	if event.ActorType == "" {
		event.ActorType = domain.ActorUser
	}

	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now()
	}

	// SECURITY: Obfuscate PII before persistence (same as AuditService.InsertEvent).
	service.ObfuscateEventPII(&event)

	return &event, nil
}

// processMessage decodes a NATS message into an AuditEvent and persists it.
func (c *EventConsumer) processMessage(ctx context.Context, msg jetstream.Msg) error {
	event, err := c.decode(msg)
	if err != nil {
		return err
	}

	if err := c.repo.Insert(ctx, event); err != nil {
		return fmt.Errorf("persist event: %w", err)
	}

	// Run ITDR detection engine on the persisted event.
	if c.engine != nil {
		c.engine.Evaluate(ctx, event)
	}

	return nil
}

// SetEngine injects the ITDR detection engine for real-time threat evaluation.
// Also wires the ITDR → CAE callback: critical detections trigger session revocation
// by publishing to the ggid.session.revoke NATS subject.
func (c *EventConsumer) SetEngine(engine *detection.Engine) {
	c.engine = engine

	// ITDR → CAE linkage: when a critical detection is persisted, publish a
	// session.revoke event so the auth service can invalidate the user's tokens.
	engine.SetCallback(func(ctx context.Context, det *domain.Detection) {
		if det.Severity != domain.SeverityCritical {
			return
		}
		if det.ActorID == nil || *det.ActorID == uuid.Nil {
			return
		}

		revokeMsg := sessionRevokeEvent{
			TenantID: det.TenantID.String(),
			UserID:   det.ActorID.String(),
			Reason:   fmt.Sprintf("itdr:%s:%s", det.RuleID, det.Title),
		}
		data, err := json.Marshal(revokeMsg)
		if err != nil {
			slog.Error("ITDR→CAE: failed to marshal session.revoke", "error", err)
			return
		}

		if err := c.nc.Publish("ggid.session.revoke", data); err != nil {
			slog.Error("ITDR→CAE: failed to publish session.revoke", "error", err)
		} else {
			slog.Info("ITDR→CAE: published session.revoke", "user_id", det.ActorID, "rule", det.RuleID, "severity", det.Severity)
		}
	})
}

// Close shuts down the consumer.
func (c *EventConsumer) Close() {
	c.cancel()
	c.nc.Close()
}
