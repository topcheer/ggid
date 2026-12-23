package repository_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run against a real PostgreSQL (TEST_DATABASE_URL): what the unit tests mock
// is exactly what failed in production. An event that carries an address went
// through ObfuscateEventPII ("a.b.x.x"), the INSERT cast it to inet, PostgreSQL
// refused it (22P02) and the event was lost after three deliveries.
//
// The stored address must also be the text the hash chain covers. The chain is
// computed in Go over the event's address, and the tools that verify it read
// the column back as host(ip_address). ip_address::text appends the netmask,
// "/32" even for a full address, so it is not that text.
func TestInsertStoresAddressAsTheChainToolsReadIt(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; the address round trip is skipped")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	// Registered before the cleanup below, so it runs after it: cleanups run in
	// reverse order.
	t.Cleanup(pool.Close)

	// A tenant of its own, so the rows touch no other chain. They go afterwards:
	// the test's tenant is no one's history. audit_events refuses DELETE (WORM
	// trigger) unless maintenance is allowed, and a failed cleanup is reported.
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
	domain.SetHashChainSecret([]byte("address-round-trip"))
	t.Cleanup(func() { domain.SetHashChainSecret(nil) })

	repo := repository.NewAuditRepository(pool)
	cases := []struct {
		name  string
		given string
		want  string
	}{
		{"IPv4", "203.0.113.77", "203.0.0.0"},
		{"IPv4 with a port", "203.0.113.77:443", "203.0.0.0"},
		{"IPv6", "2001:db8:1234:5678:9abc:def0:1234:5678", "2001:db8:1234:5678::"},
		{"what is not an address", "unknown", ""},
		{"no address", "", ""},
	}
	for _, c := range cases {
		e := &domain.AuditEvent{
			TenantID: tenant, ActorType: domain.ActorUser, Action: "user.login", Result: "success",
			IPAddress: c.given,
		}
		service.ObfuscateEventPII(e)
		if err := repo.Insert(ctx, e); err != nil {
			t.Errorf("%s: insert: %v", c.name, err)
			continue
		}
		var text, host *string
		err := pool.QueryRow(ctx,
			`SELECT ip_address::text, host(ip_address) FROM audit_events WHERE id = $1`, e.ID,
		).Scan(&text, &host)
		if err != nil {
			t.Errorf("%s: read back: %v", c.name, err)
			continue
		}
		if ptrStr(host) != c.want {
			t.Errorf("%s: host(ip_address) prints %q, want %q", c.name, ptrStr(host), c.want)
		}
		// What the service returns to a reader is the same text.
		back, err := repo.GetByID(ctx, tenant, e.ID)
		if err != nil {
			t.Errorf("%s: GetByID: %v", c.name, err)
		} else if back.IPAddress != c.want {
			t.Errorf("%s: GetByID gives %q, want %q", c.name, back.IPAddress, c.want)
		}
		// And ip_address::text is that text plus the netmask, which is why the
		// tools do not hash what it prints.
		if c.want != "" {
			suffix := "/128"
			if !strings.Contains(c.want, ":") {
				suffix = "/32"
			}
			if ptrStr(text) != c.want+suffix {
				t.Errorf("%s: ip_address::text prints %q, want %q", c.name, ptrStr(text), c.want+suffix)
			}
		}
	}

	// The chain verifies through the verify tool's own statement.
	rows, err := pool.Query(ctx, repository.ChainVerifyQuery, tenant)
	if err != nil {
		t.Fatalf("read the chain: %v", err)
	}
	defer rows.Close()
	prev, n, broken := "", 0, 0
	for rows.Next() {
		e := &domain.AuditEvent{}
		if err := rows.Scan(&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action, &e.ResourceType,
			&e.ResourceID, &e.Result, &e.IPAddress, &e.PrevHash, &e.Hash, &e.CreatedAt); err != nil {
			t.Fatalf("scan event %d: %v", n, err)
		}
		e.CreatedAt = e.CreatedAt.UTC().Truncate(time.Microsecond)
		computed := e.ComputeHash(prev)
		if e.Hash != computed || e.PrevHash != prev {
			t.Errorf("link %d does not verify: stored prev %q, want %q", n, e.PrevHash, prev)
			broken++
		}
		prev = computed
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the chain: %v", err)
	}
	if n != len(cases) {
		t.Errorf("stored %d events, want %d", n, len(cases))
	}
	if broken != 0 {
		t.Errorf("%d of %d links do not verify", broken, n)
	}
}

func ptrStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
