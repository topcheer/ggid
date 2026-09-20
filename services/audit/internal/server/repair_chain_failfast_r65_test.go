package httpserver

// (R65) Regression pin for handleRepairChain fail-fast semantics.
//
// Old shape: a batch transaction failure (Begin/SET LOCAL/UPDATE) or a
// commit failure was logged and the loop CONTINUED - all paths converged
// on 200 {"status":"ok","repaired":N} where N counted rows from rolled
// back batches, and later batches were re-hashed against a prevHash that
// was never persisted (the repair itself forged a new broken link at the
// seam). cmd/repair-chain already failed fast (`return 0,0,err`); only
// the HTTP handler diverged.
//
// Legs:
//  1. dead pool: read failure must stay 5xx (always runs).
//  2. real PG: mid-batch UPDATE failure -> 500, zero rows committed,
//     "repaired" not padded with rolled-back rows.
//  3. real PG: after the breaker is removed, repair succeeds (200,
//     repaired==3) and the stored chain verifies against ComputeHash.
//  4. real PG: 1001 rows with the breaker mid-batch-1 -> 500, and the
//     row in batch 2 keeps its ORIGINAL hash (no phantom-prevHash write).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

var r65SeedHash = strings.Repeat("0d", 32) // 64 chars, fits VARCHAR(64)

// TestRepairChain_ReadFailureIs5xx pins the always-run leg: infrastructure
// failure must surface as 5xx, never as an ok envelope.
func TestRepairChain_ReadFailureIs5xx(t *testing.T) {
	domain.SetHashChainSecret([]byte("r65-test-secret"))
	s := &HTTPServer{pool: tamperDeadPool(t)}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/repair-chain", nil)
	req.Header.Set("X-Tenant-ID", uuid.NewString())
	w := httptest.NewRecorder()
	s.handleRepairChain(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on read failure, got %d: %s", w.Code, w.Body.String())
	}
}

func r65Pool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; repair-chain fail-fast legs skipped")
	}
	p, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

// r65Seed inserts n rows with broken hashes for tenant, spaced 1s apart so
// (created_at, id) order is deterministic. The row at position breakerPos
// (1..n, ascending time) gets breakerID as its id.
func r65Seed(t *testing.T, p *pgxpool.Pool, tenant uuid.UUID, n, breakerPos int, breakerID uuid.UUID) {
	t.Helper()
	_, err := p.Exec(context.Background(), `
		INSERT INTO audit_events (id, tenant_id, actor_type, action, result, hash, prev_hash, created_at)
		SELECT CASE WHEN g = $3 THEN $4 ELSE gen_random_uuid() END,
		       $1, 'user', 'r65.repair-test', 'success', $5, '',
		       now() - ($2 - g + 1) * interval '1 second'
		FROM generate_series(1, $2) g`,
		tenant, n, breakerPos, breakerID, r65SeedHash)
	if err != nil {
		t.Fatalf("seed %d rows: %v", n, err)
	}
}

func r65BreakerOn(t *testing.T, p *pgxpool.Pool, breakerID uuid.UUID) {
	t.Helper()
	if _, err := p.Exec(context.Background(),
		`CREATE OR REPLACE FUNCTION ggid_test_repair_breaker() RETURNS trigger
		 LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'r65 repair breaker hit'; END $$;`); err != nil {
		t.Fatalf("create breaker fn: %v", err)
	}
	if _, err := p.Exec(context.Background(), fmt.Sprintf(
		`CREATE TRIGGER ggid_repair_breaker BEFORE UPDATE ON audit_events
		 FOR EACH ROW WHEN (OLD.id = '%s') EXECUTE FUNCTION ggid_test_repair_breaker();`, breakerID)); err != nil {
		t.Fatalf("create breaker trigger: %v", err)
	}
}

func r65BreakerOff(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	if _, err := p.Exec(context.Background(),
		`DROP TRIGGER IF EXISTS ggid_repair_breaker ON audit_events`); err != nil {
		t.Fatalf("drop breaker trigger: %v", err)
	}
	if _, err := p.Exec(context.Background(),
		`DROP FUNCTION IF EXISTS ggid_test_repair_breaker()`); err != nil {
		t.Fatalf("drop breaker fn: %v", err)
	}
}

func r65Cleanup(t *testing.T, p *pgxpool.Pool, tenant uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatalf("cleanup begin: %v", err)
	}
	_, _ = tx.Exec(ctx, `SET LOCAL app.allow_audit_mutation = 'on'`)
	_, derr := tx.Exec(ctx, `DELETE FROM audit_events WHERE tenant_id = $1`, tenant)
	if derr != nil {
		t.Fatalf("cleanup delete: %v", derr)
	}
	if cerr := tx.Commit(ctx); cerr != nil {
		t.Fatalf("cleanup commit: %v", cerr)
	}
}

func r65PostRepair(s *HTTPServer, tenant uuid.UUID) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/repair-chain", nil)
	req.Header.Set("X-Tenant-ID", tenant.String())
	w := httptest.NewRecorder()
	s.handleRepairChain(w, req)
	return w
}

func r65SeededCount(t *testing.T, p *pgxpool.Pool, tenant uuid.UUID) int {
	t.Helper()
	var n int
	if err := p.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND hash = $2`,
		tenant, r65SeedHash).Scan(&n); err != nil {
		t.Fatalf("count seeded rows: %v", err)
	}
	return n
}

// TestRepairChain_MidBatchFailureFailsClosed: 3 rows, breaker on the 2nd.
// Old code: rows 1 counted, batch rolled back, 200 {"repaired":1} with
// zero rows actually committed. New code: 500, all rows untouched.
func TestRepairChain_MidBatchFailureFailsClosed(t *testing.T) {
	domain.SetHashChainSecret([]byte("r65-test-secret"))
	p := r65Pool(t)
	tenant := uuid.New()
	breaker := uuid.New()
	r65Seed(t, p, tenant, 3, 2, breaker)
	t.Cleanup(func() { r65BreakerOff(t, p); r65Cleanup(t, p, tenant) })
	r65BreakerOn(t, p, breaker)

	s := &HTTPServer{pool: p}
	w := r65PostRepair(s, tenant)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on mid-batch tx failure, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"status"`) && strings.Contains(w.Body.String(), `"ok"`) {
		t.Fatalf("error response must not carry an ok envelope: %s", w.Body.String())
	}
	if n := r65SeededCount(t, p, tenant); n != 3 {
		t.Fatalf("rolled-back batch must leave all rows untouched, want 3 seeded rows, got %d", n)
	}
}

// TestRepairChain_HonestSuccessAfterBreakerRemoved: same tenant after the
// breaker is dropped -> 200, repaired==3, and the stored chain verifies
// against domain.ComputeHash.
func TestRepairChain_HonestSuccessAfterBreakerRemoved(t *testing.T) {
	domain.SetHashChainSecret([]byte("r65-test-secret"))
	p := r65Pool(t)
	tenant := uuid.New()
	breaker := uuid.New()
	r65Seed(t, p, tenant, 3, 2, breaker)
	t.Cleanup(func() { r65Cleanup(t, p, tenant) })
	r65BreakerOn(t, p, breaker)

	s := &HTTPServer{pool: p}
	if w := r65PostRepair(s, tenant); w.Code != http.StatusInternalServerError {
		t.Fatalf("breaker leg: expected 500, got %d", w.Code)
	}
	r65BreakerOff(t, p)

	w := r65PostRepair(s, tenant)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 after breaker removed, got %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Status      string `json:"status"`
		TotalEvents int    `json:"total_events"`
		Repaired    int    `json:"repaired"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 200 body: %v: %s", err, w.Body.String())
	}
	if body.Status != "ok" || body.TotalEvents != 3 || body.Repaired != 3 {
		t.Fatalf("honest success: want ok/3/3, got %q/%d/%d", body.Status, body.TotalEvents, body.Repaired)
	}
	r65VerifyChain(t, p, tenant)
}

// TestRepairChain_PhantomPrevHashNotWritten: 1001 rows, breaker at position
// 500 (mid batch 1 of 1000). Old code rolled batch 1 back, CONTINUED to
// batch 2 and committed row 1001 re-hashed against the phantom prevHash of
// the rolled-back batch - the repair itself corrupted the chain at the
// seam, still reporting 200. New code: 500, and every row (including the
// batch-2 row) keeps its original hash.
func TestRepairChain_PhantomPrevHashNotWritten(t *testing.T) {
	domain.SetHashChainSecret([]byte("r65-test-secret"))
	p := r65Pool(t)
	tenant := uuid.New()
	breaker := uuid.New()
	r65Seed(t, p, tenant, 1001, 500, breaker)
	t.Cleanup(func() { r65BreakerOff(t, p); r65Cleanup(t, p, tenant) })
	r65BreakerOn(t, p, breaker)

	s := &HTTPServer{pool: p}
	w := r65PostRepair(s, tenant)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on mid-batch-1 failure, got %d: %s", w.Code, w.Body.String())
	}
	if n := r65SeededCount(t, p, tenant); n != 1001 {
		t.Fatalf("no row may be written against a phantom prevHash: want all 1001 seeded rows intact, got %d", n)
	}
}

// r65VerifyChain recomputes the whole chain in Go and compares against the
// stored hash/prev_hash.
func r65VerifyChain(t *testing.T, p *pgxpool.Pool, tenant uuid.UUID) {
	t.Helper()
	rows, err := p.Query(context.Background(), `
		SELECT id, tenant_id, actor_type, NULLIF(actor_id, '00000000-0000-0000-0000-000000000000'),
		       COALESCE(actor_name,''), action,
		       COALESCE(resource_type, ''), NULLIF(resource_id, '00000000-0000-0000-0000-000000000000'),
		       COALESCE(resource_name,''), result,
		       COALESCE(host(ip_address), ''),
		       COALESCE(user_agent,''), COALESCE(request_id,''),
		       created_at, hash, prev_hash
		FROM audit_events
		WHERE tenant_id = $1
		ORDER BY created_at ASC, id ASC`, tenant)
	if err != nil {
		t.Fatalf("verify query: %v", err)
	}
	defer rows.Close()

	prev := ""
	n := 0
	for rows.Next() {
		var e domain.AuditEvent
		var storedHash, storedPrev string
		if err := rows.Scan(
			&e.ID, &e.TenantID, &e.ActorType, &e.ActorID, &e.ActorName, &e.Action,
			&e.ResourceType, &e.ResourceID, &e.ResourceName, &e.Result,
			&e.IPAddress, &e.UserAgent, &e.RequestID, &e.CreatedAt,
			&storedHash, &storedPrev,
		); err != nil {
			t.Fatalf("verify scan: %v", err)
		}
		if storedPrev != prev {
			t.Fatalf("row %d: prev_hash mismatch: stored %q want %q", n, storedPrev, prev)
		}
		if want := e.ComputeHash(prev); storedHash != want {
			t.Fatalf("row %d: hash mismatch: stored %q want %q", n, storedHash, want)
		}
		prev = storedHash
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("verify iterate: %v", err)
	}
	if n == 0 {
		t.Fatal("verify found no rows")
	}
}
