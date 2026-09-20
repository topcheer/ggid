package server

// (#949 R55) caeRun fake-success nail: the manual CAE sweep endpoint used to
// skip the real scanner entirely (runCAESweep, the cron's sweeper) and
// instead log ONE synthetic action:"allow" evaluation for SessionID
// "manual-sweep", answering 200 {"evaluated":1,"message":"CAE sweep
// completed"} - an operator responding to an incident believed stolen
// sessions had been re-evaluated while revocation waited for the next cron
// tick. Discriminators: the no-pool branch must degrade honestly (no
// "completed" claim), and a wired pool must select the REAL sweep branch
// (which can only report session-query-derived counts, never the fabricated
// evaluated:1). Also covers caeStatus no longer folding DB errors into
// zero-stats 200.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func r949RunReq() (*http.Request, uuid.UUID) {
	tid := uuid.New()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/cae/run", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // (#309 R126) CA family gated
	return reqWithTenantContext(req, tid), tid
}

// TestCAERun_NoPoolDegradesHonestly_R949: repos configured but no DB pool
// must NOT claim completion and must NOT fabricate evaluated:1.
func TestCAERun_NoPoolDegradesHonestly_R949(t *testing.T) {
	h := newTestHandlerWithCAE() // caeRepo+capRepo set, pool nil
	req, _ := r949RunReq()
	w := httptest.NewRecorder()
	h.handleCAE(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "sweep completed") {
		t.Fatalf("no-pool run must not claim sweep completed, body=%s", body)
	}
	if !strings.Contains(body, "no database connection") {
		t.Fatalf("no-pool run must degrade honestly, body=%s", body)
	}
	if strings.Contains(body, `"evaluated":1`) {
		t.Fatalf("fabricated evaluated:1 must be gone, body=%s", body)
	}
}

// r949UnreachablePool returns a lazily-connected pool pointed at a closed
// port: non-nil (selects the real sweep branch) but every query fails fast.
func r949UnreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig("postgres://nobody:nopass@127.0.0.1:1/r949?sslmode=disable")
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.ConnConfig.ConnectTimeout = 500 * time.Millisecond
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("lazy pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestCAERun_WiredPoolSelectsRealSweep_R949: with a pool wired the response
// comes from the REAL runCAESweep branch. Against an unreachable DB the sweep
// logs a query error and reports evaluated:0 - the old fake contract
// invariably reported evaluated:1, so :0 + "sweep completed" proves the real
// branch answered.
func TestCAERun_WiredPoolSelectsRealSweep_R949(t *testing.T) {
	h := newTestHandlerWithCAE()
	h.pool = r949UnreachablePool(t)
	req, _ := r949RunReq()
	w := httptest.NewRecorder()
	h.handleCAE(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "sweep completed") {
		t.Fatalf("wired-pool run should report the real sweep summary, body=%s", body)
	}
	if strings.Contains(body, `"evaluated":1`) {
		t.Fatalf("synthetic evaluated:1 must never come back, body=%s", body)
	}
	if !strings.Contains(body, `"evaluated":0`) {
		t.Fatalf("unreachable-DB sweep must report evaluated:0, body=%s", body)
	}
}

// TestCAEStatus_QueryErrorNoLongerFoldsTo200_R949: a failing stats query
// must 500 instead of zero-stats 200 (operator must distinguish "no
// evaluations" from "stats broken" during incident response).
func TestCAEStatus_QueryErrorNoLongerFoldsTo200_R949(t *testing.T) {
	pool := r949UnreachablePool(t)
	h := &Handler{
		caeRepo: repository.NewCAERepository(pool),
	}
	tid := uuid.New()
	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/cae/status", nil)
	statusReq.Header.Set("X-Scopes", "tenant:admin")
	statusReq = reqWithTenantContext(statusReq, tid)
	w := httptest.NewRecorder()
	h.handleCAE(w, statusReq)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("failing CountByAction must 500, got %d body=%s", w.Code, w.Body.String())
	}
}
