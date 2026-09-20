package main

import (
	"context"
	"fmt"
	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"log"
	"os"
	"time"
)

func main() {
	secret := os.Getenv("AUDIT_HASH_CHAIN_SECRET")
	if secret == "" {
		log.Fatal("AUDIT_HASH_CHAIN_SECRET required")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL required")
	}
	domain.SetHashChainSecret([]byte(secret))
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		log.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	rows, err := pool.Query(context.Background(), "SELECT DISTINCT tenant_id FROM audit_events")
	if err != nil {
		log.Fatalf("query tenants: %v", err)
	}
	var tenants []uuid.UUID
	for rows.Next() {
		var t uuid.UUID
		if err := rows.Scan(&t); err != nil {
			log.Fatalf("scan tenant id: %v", err)
		}
		tenants = append(tenants, t)
	}
	// (#964 R61) no rows.Err() meant a mid-iteration disconnect silently
	// truncated the tenant list - verification could "pass" on partial data.
	if err := rows.Err(); err != nil {
		log.Fatalf("iterate tenants: %v", err)
	}
	rows.Close()

	totalBroken := 0
	for _, tid := range tenants {
		evRows, err := pool.Query(context.Background(), `
			SELECT id, tenant_id, actor_type, actor_id, action,
			       COALESCE(resource_type,''), COALESCE(resource_id::text,''), result,
			       COALESCE(ip_address::text,''), COALESCE(prev_hash,''), COALESCE(hash,''), created_at
			FROM audit_events WHERE tenant_id = $1 ORDER BY created_at ASC, id ASC
		`, tid)
		if err != nil {
			log.Fatalf("query events for tenant %s: %v", tid, err)
		}
		prevHash := ""
		tenantBroken := 0
		for evRows.Next() {
			e := &domain.AuditEvent{}
			// (#964 R61) swallowed scan errors fed zero-valued events into the
			// hash comparison - garbage verdicts on schema/type drift.
			if err := evRows.Scan(&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
				&e.ResourceType, &e.ResourceID, &e.Result, &e.IPAddress,
				&e.PrevHash, &e.Hash, &e.CreatedAt); err != nil {
				log.Fatalf("scan audit event (tenant %s): %v", tid, err)
			}
			e.CreatedAt = e.CreatedAt.UTC().Truncate(time.Microsecond)
			computed := e.ComputeHash(prevHash)
			if e.Hash != computed || e.PrevHash != prevHash {
				tenantBroken++
			}
			prevHash = computed
		}
		// (#964 R61) truncated iteration reported "0 broken chains" - the
		// tamper-evidence tool failed open on DB faults.
		if err := evRows.Err(); err != nil {
			log.Fatalf("iterate events for tenant %s: %v", tid, err)
		}
		evRows.Close()
		if tenantBroken > 0 {
			fmt.Printf("tenant %s: %d broken\n", tid.String()[:8], tenantBroken)
		}
		totalBroken += tenantBroken
	}
	fmt.Printf("Total broken chains: %d\n", totalBroken)
	// (#964 R61 follow-up, sa-118) detected tampering must also exit non-zero,
	// otherwise automation reading the exit code sees success on a broken chain.
	if totalBroken > 0 {
		os.Exit(1)
	}
}
