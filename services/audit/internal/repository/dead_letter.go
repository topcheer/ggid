package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DeadLetter is an audit event the consumer could not store, kept so that it
// is not lost.
//
// Payload is the event exactly as the consumer tried to store it: masked the
// way a stored event is, or the bytes as received when they could not be
// decoded at all. Nothing here is an audit record: the table is outside the
// hash chain and may be updated (a row is marked when it is replayed).
type DeadLetter struct {
	ID             uuid.UUID
	TenantID       *uuid.UUID
	StreamSequence int64
	Subject        string
	Payload        []byte
	Error          string
	Attempts       int
	FailedAt       time.Time
}

// DeadLetterRepository keeps the events that could not be stored.
type DeadLetterRepository struct {
	db *pgxpool.Pool
}

func NewDeadLetterRepository(db *pgxpool.Pool) *DeadLetterRepository {
	return &DeadLetterRepository{db: db}
}

// EnsureSchema creates the table. The service creates its other tables at
// startup the same way; there is no migration step for them.
func (r *DeadLetterRepository) EnsureSchema(ctx context.Context) error {
	_, err := r.db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS audit_dead_letters (
			id              uuid PRIMARY KEY,
			tenant_id       uuid,
			stream_sequence bigint,
			subject         text NOT NULL,
			payload         bytea NOT NULL,
			error           text NOT NULL,
			attempts        integer NOT NULL,
			failed_at       timestamptz NOT NULL,
			replayed_at     timestamptz
		);
		CREATE INDEX IF NOT EXISTS audit_dead_letters_pending_idx
			ON audit_dead_letters (failed_at) WHERE replayed_at IS NULL;`)
	if err != nil {
		return fmt.Errorf("create audit_dead_letters: %w", err)
	}
	return nil
}

// Store keeps one event that could not be stored.
func (r *DeadLetterRepository) Store(ctx context.Context, dl *DeadLetter) error {
	if dl.ID == uuid.Nil {
		dl.ID = uuid.New()
	}
	if dl.FailedAt.IsZero() {
		dl.FailedAt = time.Now()
	}
	_, err := r.db.Exec(ctx, `
		INSERT INTO audit_dead_letters
			(id, tenant_id, stream_sequence, subject, payload, error, attempts, failed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		dl.ID, dl.TenantID, dl.StreamSequence, dl.Subject, dl.Payload, dl.Error, dl.Attempts, dl.FailedAt)
	if err != nil {
		return fmt.Errorf("store dead letter: %w", err)
	}
	return nil
}

// CountPending returns how many kept events have not been replayed yet.
func (r *DeadLetterRepository) CountPending(ctx context.Context) (int64, error) {
	var n int64
	err := r.db.QueryRow(ctx,
		`SELECT count(*) FROM audit_dead_letters WHERE replayed_at IS NULL`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count dead letters: %w", err)
	}
	return n, nil
}

// ListPending returns up to limit kept events that have not been replayed,
// oldest first.
func (r *DeadLetterRepository) ListPending(ctx context.Context, limit int) ([]DeadLetter, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, tenant_id, stream_sequence, subject, payload, error, attempts, failed_at
		FROM audit_dead_letters WHERE replayed_at IS NULL
		ORDER BY failed_at ASC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list dead letters: %w", err)
	}
	defer rows.Close()

	out := make([]DeadLetter, 0, limit)
	for rows.Next() {
		var dl DeadLetter
		if err := rows.Scan(&dl.ID, &dl.TenantID, &dl.StreamSequence, &dl.Subject, &dl.Payload, &dl.Error, &dl.Attempts, &dl.FailedAt); err != nil {
			return nil, fmt.Errorf("read dead letter: %w", err)
		}
		out = append(out, dl)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read dead letters: %w", err)
	}
	return out, nil
}

// MarkReplayed records that kept events have been stored.
func (r *DeadLetterRepository) MarkReplayed(ctx context.Context, ids []uuid.UUID, at time.Time) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := r.db.Exec(ctx,
		`UPDATE audit_dead_letters SET replayed_at = $1 WHERE id = ANY($2::uuid[]) AND replayed_at IS NULL`,
		at, ids)
	if err != nil {
		return 0, fmt.Errorf("mark dead letters replayed: %w", err)
	}
	return tag.RowsAffected(), nil
}
