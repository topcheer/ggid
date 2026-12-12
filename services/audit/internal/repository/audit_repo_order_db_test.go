package repository_test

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

// Run against a real PostgreSQL (TEST_DATABASE_URL).
//
// The chain is read in order of created_at and written by appending to the
// newest link. An event that did not sort after that link put the chain out of
// order: two events in the same microsecond forked it, and an event that
// arrived late (a retry, a replay) broke every link from where it sorted. A
// late event now takes a timestamp just past the tip's.
func TestInsertKeepsTheChainInOrderWhenEventsArriveLate(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; the chain order is skipped")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	tenant := uuid.New()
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
		if err := tx.Commit(context.Background()); err != nil {
			t.Errorf("commit the cleanup: %v", err)
		}
	})
	domain.SetHashChainSecret([]byte("chain-order"))
	t.Cleanup(func() { domain.SetHashChainSecret(nil) })

	repo := repository.NewAuditRepository(pool)
	t0 := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	stamps := []time.Time{
		t0,                 // first
		t0,                 // the same microsecond: forked the chain
		t0.Add(-time.Hour), // late, as a retry or a replay is
		t0.Add(time.Hour),  // in order
	}
	for i, at := range stamps {
		e := &domain.AuditEvent{
			TenantID:  tenant,
			ActorType: domain.ActorUser,
			Action:    fmt.Sprintf("user.login.%d", i),
			Result:    "success",
			CreatedAt: at,
		}
		if err := repo.Insert(ctx, e); err != nil {
			t.Fatalf("insert event %d: %v", i, err)
		}
	}

	rows, err := pool.Query(ctx, repository.ChainVerifyQuery, tenant)
	if err != nil {
		t.Fatalf("read the chain: %v", err)
	}
	defer rows.Close()

	// Read as cmd/verify-chain reads.
	prevHash := ""
	var previous time.Time
	broken := 0
	var order []string
	var got []time.Time
	for rows.Next() {
		e := &domain.AuditEvent{}
		if err := rows.Scan(&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
			&e.ResourceType, &e.ResourceID, &e.Result, &e.IPAddress,
			&e.PrevHash, &e.Hash, &e.CreatedAt); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		e.CreatedAt = e.CreatedAt.UTC().Truncate(time.Microsecond)
		if e.Hash != e.ComputeHash(prevHash) || e.PrevHash != prevHash {
			broken++
		}
		if !previous.IsZero() && !e.CreatedAt.After(previous) {
			t.Errorf("row %s (%s) is not after the row read before it", e.Action, e.CreatedAt.Format("15:04:05.000000"))
		}
		previous = e.CreatedAt
		order = append(order, e.Action)
		got = append(got, e.CreatedAt)
		prevHash = e.ComputeHash(prevHash)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the chain: %v", err)
	}

	if broken != 0 {
		t.Errorf("%d broken links out of %d", broken, len(stamps))
	}
	// Insertion order, whatever timestamps the events arrived with.
	for i, action := range order {
		if want := fmt.Sprintf("user.login.%d", i); action != want {
			t.Errorf("the chain reads %s at place %d, want %s", action, i, want)
		}
	}
	want := []time.Time{t0, t0.Add(time.Microsecond), t0.Add(2 * time.Microsecond), t0.Add(time.Hour)}
	if len(got) != len(want) {
		t.Fatalf("%d rows read, want %d", len(got), len(want))
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Errorf("row %d is stored at %s, want %s", i, got[i].Format("15:04:05.000000"), want[i].Format("15:04:05.000000"))
		}
	}
}
