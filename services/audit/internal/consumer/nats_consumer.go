// Package consumer provides the NATS JetStream consumer for audit events.
package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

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

// EventConsumer subscribes to audit events from NATS JetStream and persists them.
type EventConsumer struct {
	nc     *nats.Conn
	js     jetstream.JetStream
	repo   *repository.AuditRepository
	engine *detection.Engine
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc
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
						if err := c.processMessage(ctx, msg); err != nil {
							slog.Error("Audit Consumer: process error", "error", err)
							_ = msg.Nak()
						} else {
							_ = msg.Ack()
						}
					}()
				}
			}()
		}
	}()

	return nil
}

// processMessage decodes a NATS message into an AuditEvent and persists it.
func (c *EventConsumer) processMessage(ctx context.Context, msg jetstream.Msg) error {
	var event domain.AuditEvent
	if err := json.Unmarshal(msg.Data(), &event); err != nil {
		// If we can't decode, ack and drop — don't retry forever.
		slog.Error("Audit Consumer: failed to decode event", "error", err)
		return nil // returning nil so _ = msg.Ack() is called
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

	if err := c.repo.Insert(ctx, &event); err != nil {
		return fmt.Errorf("persist event: %w", err)
	}

	// Run ITDR detection engine on the persisted event.
	if c.engine != nil {
		c.engine.Evaluate(ctx, &event)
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
