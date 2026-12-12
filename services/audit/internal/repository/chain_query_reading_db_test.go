package repository_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/repository"
)

// Run against a real PostgreSQL (TEST_DATABASE_URL).
//
// An event may name no actor and no resource, or name them as the zero UUID:
// the services send both. Each is hashed as it was held - nothing as "", the
// zero UUID written out - so the chain query has to read each as it is stored.
// It read the zero UUID as nothing, and from the first such row of a tenant on
// every row after it failed verification: in production, every row.
func TestChainQueryReadsAnAbsentIdentifierAsItWasHashed(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; the chain reading is skipped")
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
	domain.SetHashChainSecret([]byte("chain-reading"))
	t.Cleanup(func() { domain.SetHashChainSecret(nil) })

	someone, something := uuid.New(), uuid.New()
	zero := uuid.Nil
	events := []struct {
		what            string
		actor, resource *uuid.UUID
	}{
		{"without an actor", nil, nil},
		{"with the zero UUID as the actor", &zero, nil},
		{"with the zero UUID as the resource", nil, &zero},
		{"with an actor and a resource", &someone, &something},
	}
	repo := repository.NewAuditRepository(pool)
	t0 := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	for i, c := range events {
		e := &domain.AuditEvent{
			TenantID: tenant, ActorType: domain.ActorUser, ActorID: c.actor, ResourceID: c.resource,
			Action: fmt.Sprintf("user.login.%d", i), Result: "success",
			CreatedAt: t0.Add(time.Duration(i) * time.Minute),
		}
		if err := repo.Insert(ctx, e); err != nil {
			t.Fatalf("insert the event %s: %v", c.what, err)
		}
	}

	rows, err := pool.Query(ctx, repository.ChainVerifyQuery, tenant)
	if err != nil {
		t.Fatalf("read the chain: %v", err)
	}
	defer rows.Close()

	// Read as cmd/verify-chain reads.
	prevHash := ""
	verified := 0
	for rows.Next() {
		e := &domain.AuditEvent{}
		if err := rows.Scan(&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
			&e.ResourceType, &e.ResourceID, &e.Result, &e.IPAddress,
			&e.PrevHash, &e.Hash, &e.CreatedAt); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		e.CreatedAt = e.CreatedAt.UTC().Truncate(time.Microsecond)
		computed, ok := e.LinkHash(prevHash)
		if !ok || e.PrevHash != prevHash {
			t.Errorf("the event %s does not verify: the chain query reads it differently than it was hashed", events[verified].what)
		}
		prevHash = computed
		verified++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the chain: %v", err)
	}
	if verified != len(events) {
		t.Fatalf("read %d events, want %d", verified, len(events))
	}
}
