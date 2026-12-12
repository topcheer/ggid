package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run against a real PostgreSQL (TEST_DATABASE_URL): a kept event has to end
// up in the audit log as a link of its tenant's chain, exactly once.
func TestReplayPutsKeptEventsBack(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; the replay is skipped")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	tenant := uuid.New()
	kept := repository.NewDeadLetterRepository(pool)
	if err := kept.EnsureSchema(ctx); err != nil {
		t.Fatalf("create the table: %v", err)
	}
	t.Cleanup(func() {
		tx, err := pool.Begin(context.Background())
		if err != nil {
			t.Errorf("begin the cleanup: %v", err)
			return
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(context.Background(), `SET LOCAL app.allow_audit_mutation = 'on'`); err != nil {
			t.Errorf("allow the cleanup: %v", err)
			return
		}
		if _, err := tx.Exec(context.Background(), `DELETE FROM audit_events WHERE tenant_id = $1`, tenant); err != nil {
			t.Errorf("remove the test's events: %v", err)
			return
		}
		if _, err := tx.Exec(context.Background(), `DELETE FROM audit_dead_letters WHERE tenant_id = $1 OR error = $2`, tenant, "replay test: not an event"); err != nil {
			t.Errorf("remove the test's kept events: %v", err)
			return
		}
		if err := tx.Commit(context.Background()); err != nil {
			t.Errorf("commit the cleanup: %v", err)
		}
	})
	domain.SetHashChainSecret([]byte("replay"))
	t.Cleanup(func() { domain.SetHashChainSecret(nil) })

	// An event as the consumer keeps it: masked, with the address that made
	// it fail to store now in the form the column takes.
	payload := []byte(fmt.Sprintf(`{"tenant_id":%q,"actor_type":"user","actor_name":"s***@example.test",`+
		`"action":"user.login","result":"success","ip_address":"203.0.0.0","created_at":"2026-12-12T05:00:00Z"}`, tenant))
	if err := kept.Store(ctx, &repository.DeadLetter{
		TenantID: &tenant, Subject: "audit.events", Payload: payload, Error: "persist event: connection refused", Attempts: 5,
	}); err != nil {
		t.Fatalf("keep the event: %v", err)
	}
	if err := kept.Store(ctx, &repository.DeadLetter{
		Subject: "audit.events", Payload: []byte("not an event"), Error: "replay test: not an event", Attempts: 1,
	}); err != nil {
		t.Fatalf("keep the bytes: %v", err)
	}
	waiting, err := kept.CountPending(ctx)
	if err != nil || waiting != 2 {
		t.Fatalf("kept events waiting: %d, %v (want 2: the table started empty)", waiting, err)
	}

	stored := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
			t.Fatalf("count the audit log: %v", err)
		}
		return n
	}

	// A dry run reports and writes nothing.
	o, err := replay(ctx, pool, 100, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if o.Found != 2 || o.Replayed != 1 || o.Failed != 0 || o.NotAnEvent != 1 {
		t.Errorf("dry run outcome: %+v", o)
	}
	if stored() != 0 {
		t.Fatalf("a dry run stored %d events, want 0", stored())
	}
	if n, _ := kept.CountPending(ctx); n != 2 {
		t.Errorf("a dry run left %d kept events waiting, want 2", n)
	}

	// The run.
	o, err = replay(ctx, pool, 100, false)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if o.Replayed != 1 || o.Failed != 0 || o.NotAnEvent != 1 {
		t.Errorf("outcome: %+v", o)
	}
	if stored() != 1 {
		t.Fatalf("%d events in the audit log, want 1", stored())
	}
	if n, _ := kept.CountPending(ctx); n != 1 {
		t.Errorf("%d kept events waiting, want 1 (the bytes that are not an event)", n)
	}

	// What was put back is a link of the tenant's chain.
	rows, err := pool.Query(ctx, repository.ChainVerifyQuery, tenant)
	if err != nil {
		t.Fatalf("read the chain: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("the chain is empty")
	}
	e := &domain.AuditEvent{}
	if err := rows.Scan(&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
		&e.ResourceType, &e.ResourceID, &e.Result, &e.IPAddress,
		&e.PrevHash, &e.Hash, &e.CreatedAt); err != nil {
		t.Fatalf("scan the event: %v", err)
	}
	e.CreatedAt = e.CreatedAt.UTC().Truncate(time.Microsecond)
	if e.Action != "user.login" || e.IPAddress != "203.0.0.0" {
		t.Errorf("the event put back: %+v", e)
	}
	if e.PrevHash != "" || e.Hash != e.ComputeHash("") {
		t.Error("the event put back is not the first link of the chain")
	}

	// A second run does not store it twice.
	o, err = replay(ctx, pool, 100, false)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if o.Replayed != 0 || o.NotAnEvent != 1 {
		t.Errorf("second run outcome: %+v", o)
	}
	if stored() != 1 {
		t.Errorf("%d events in the audit log after a second run, want 1", stored())
	}
}
