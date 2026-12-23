package repository

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run against a real PostgreSQL (TEST_DATABASE_URL): a kept event has to be
// there after a restart, so the table, the round trip and the marking are
// tested on the real thing.
func TestDeadLettersRoundTrip(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; the dead letter round trip is skipped")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	// Cleanups run last first: this one is registered before the one that
	// removes the rows, so the pool is still open when they are removed.
	t.Cleanup(pool.Close)

	dl := NewDeadLetterRepository(pool)
	if err := dl.EnsureSchema(ctx); err != nil {
		t.Fatalf("create the table: %v", err)
	}
	// A second start finds it there.
	if err := dl.EnsureSchema(ctx); err != nil {
		t.Fatalf("create the table again: %v", err)
	}

	before, err := dl.CountPending(ctx)
	if err != nil {
		t.Fatalf("count before: %v", err)
	}

	tenant := uuid.MustParse("332f0d75-66df-48c5-8bb7-a50dc04e3962")
	payload := []byte(`{"action":"user.login","ip_address":"198.51.0.0"}`)
	first := &DeadLetter{
		TenantID:       &tenant,
		StreamSequence: 4242,
		Subject:        "audit.events",
		Payload:        payload,
		Error:          `invalid input syntax for type inet: "198.51.x.x"`,
		Attempts:       5,
		FailedAt:       time.Now().Add(-time.Minute),
	}
	second := &DeadLetter{
		Subject:  "audit.events",
		Payload:  []byte("not an event"),
		Error:    "not an audit event: invalid character 'o' looking for beginning of value",
		Attempts: 1,
	}
	t.Cleanup(func() {
		// This table is not write-once: it is not an audit record.
		if _, err := pool.Exec(context.Background(),
			`DELETE FROM audit_dead_letters WHERE id = ANY($1::uuid[])`,
			[]uuid.UUID{first.ID, second.ID}); err != nil {
			t.Errorf("remove the rows this test kept: %v", err)
		}
	})

	if err := dl.Store(ctx, first); err != nil {
		t.Fatalf("store the first: %v", err)
	}
	if err := dl.Store(ctx, second); err != nil {
		t.Fatalf("store the second: %v", err)
	}
	if first.ID == uuid.Nil || second.ID == uuid.Nil {
		t.Fatalf("Store assigns the id: %v %v", first.ID, second.ID)
	}

	after, err := dl.CountPending(ctx)
	if err != nil {
		t.Fatalf("count after: %v", err)
	}
	if after != before+2 {
		t.Errorf("%d kept events waiting after storing two (were %d)", after, before)
	}

	rows, err := dl.ListPending(ctx, 50)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var gotFirst, gotSecond *DeadLetter
	for i := range rows {
		switch rows[i].ID {
		case first.ID:
			gotFirst = &rows[i]
		case second.ID:
			gotSecond = &rows[i]
		}
	}
	if gotFirst == nil || gotSecond == nil {
		t.Fatalf("both kept events are listed: first=%v second=%v", gotFirst != nil, gotSecond != nil)
	}
	if !bytes.Equal(gotFirst.Payload, payload) {
		t.Errorf("the first is kept as it was: %s", gotFirst.Payload)
	}
	if gotFirst.TenantID == nil || *gotFirst.TenantID != tenant {
		t.Errorf("tenant of the first: %v", gotFirst.TenantID)
	}
	if gotFirst.StreamSequence != 4242 || gotFirst.Attempts != 5 {
		t.Errorf("sequence and attempts of the first: %d, %d", gotFirst.StreamSequence, gotFirst.Attempts)
	}
	if gotFirst.Error != first.Error {
		t.Errorf("error of the first: %q", gotFirst.Error)
	}
	if !bytes.Equal(gotSecond.Payload, []byte("not an event")) {
		t.Errorf("the second is kept as the bytes received: %s", gotSecond.Payload)
	}
	// Oldest first.
	for i, row := range rows {
		if row.ID == second.ID {
			for _, later := range rows[i+1:] {
				if later.ID == first.ID {
					t.Error("the event kept a minute ago is listed after the one kept now")
				}
			}
		}
	}

	marked, err := dl.MarkReplayed(ctx, []uuid.UUID{first.ID}, time.Now())
	if err != nil {
		t.Fatalf("mark replayed: %v", err)
	}
	if marked != 1 {
		t.Errorf("%d rows marked, want 1", marked)
	}
	if n, _ := dl.CountPending(ctx); n != before+1 {
		t.Errorf("%d kept events waiting after one was replayed (were %d)", n, before)
	}
	// Marking again changes nothing.
	if marked, _ := dl.MarkReplayed(ctx, []uuid.UUID{first.ID}, time.Now()); marked != 0 {
		t.Errorf("%d rows marked a second time, want 0", marked)
	}
	if marked, _ := dl.MarkReplayed(ctx, nil, time.Now()); marked != 0 {
		t.Errorf("%d rows marked for no ids, want 0", marked)
	}
}
