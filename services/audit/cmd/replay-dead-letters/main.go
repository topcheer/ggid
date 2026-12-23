// Command replay-dead-letters puts kept events back into the audit log.
//
// The audit service keeps an event it could not store in audit_dead_letters
// (see internal/consumer). Once the cause is fixed, this stores those events
// through the same write the service uses, so each one gets its place in the
// hash chain, and marks them replayed. An event that fails again stays where
// it is. Bytes that are not an event stay too: someone has to look at them.
//
// Environment: DATABASE_URL and AUDIT_HASH_CHAIN_SECRET, as for verify-chain.
// REPLAY_LIMIT caps how many are put back in one run (1000). REPLAY_DRY_RUN=true
// reports what would be done and writes nothing.
//
// Run it against the audit database:
//
//	DATABASE_URL=... AUDIT_HASH_CHAIN_SECRET=... go run ./services/audit/cmd/replay-dead-letters
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// outcome is what one run did.
type outcome struct {
	Found      int // kept events waiting
	Replayed   int // put back into the audit log
	Failed     int // could not be stored again
	NotAnEvent int // bytes that are not an event
}

func main() {
	secret := os.Getenv("AUDIT_HASH_CHAIN_SECRET")
	if secret == "" {
		log.Fatal("AUDIT_HASH_CHAIN_SECRET required")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL required")
	}
	limit := 1000
	if v := os.Getenv("REPLAY_LIMIT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			log.Fatalf("REPLAY_LIMIT must be a positive number, got %q", v)
		}
		limit = n
	}
	dryRun := os.Getenv("REPLAY_DRY_RUN") == "true"

	domain.SetHashChainSecret([]byte(secret))
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		log.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	o, err := replay(context.Background(), pool, limit, dryRun)
	if err != nil {
		log.Fatalf("replay: %v", err)
	}
	verb := "put back"
	if dryRun {
		verb = "to put back"
	}
	fmt.Printf("kept events waiting: %d; %s: %d; could not be stored again: %d; not an event: %d\n",
		o.Found, verb, o.Replayed, o.Failed, o.NotAnEvent)
	if o.Failed > 0 || o.NotAnEvent > 0 {
		os.Exit(1)
	}
}

// replay stores the kept events of one tenant-chain after the other, oldest
// first, and marks the ones that were stored.
func replay(ctx context.Context, pool *pgxpool.Pool, limit int, dryRun bool) (outcome, error) {
	o := outcome{}
	kept := repository.NewDeadLetterRepository(pool)
	if err := kept.EnsureSchema(ctx); err != nil {
		return o, err
	}
	rows, err := kept.ListPending(ctx, limit)
	if err != nil {
		return o, err
	}
	o.Found = len(rows)
	if dryRun {
		for _, row := range rows {
			var event domain.AuditEvent
			if json.Unmarshal(row.Payload, &event) != nil {
				o.NotAnEvent++
			}
		}
		o.Replayed = o.Found - o.NotAnEvent
		return o, nil
	}

	events := repository.NewAuditRepository(pool)
	var stored []uuid.UUID
	for _, row := range rows {
		var event domain.AuditEvent
		if err := json.Unmarshal(row.Payload, &event); err != nil {
			// Cannot be helped by a new attempt: these bytes are not an event.
			o.NotAnEvent++
			fmt.Printf("  %s: not an event, left as it is (%v)\n", row.ID, err)
			continue
		}
		// The payload is the event as it would have been stored, already
		// masked; it is not masked again. Insert gives it a place in the
		// chain after the last link of its tenant.
		if err := events.Insert(ctx, &event); err != nil {
			o.Failed++
			fmt.Printf("  %s: could not be stored again: %v\n", row.ID, err)
			continue
		}
		stored = append(stored, row.ID)
	}
	if _, err := kept.MarkReplayed(ctx, stored, time.Now()); err != nil {
		// They are in the audit log now; say so loudly rather than roll
		// anything back, or the next run would store them twice.
		return outcome{}, fmt.Errorf("%d events were put back but could not be marked replayed: %w", len(stored), err)
	}
	o.Replayed = len(stored)
	return o, nil
}
