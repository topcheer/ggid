package httpserver

// (#956 family, R59) Regression pin: handlePDPDecisions dropped the
// ListDecisions error, so a DB fault fabricated an empty 200 decision log
// (canon: honest 500). P2 admin-gate leg for this endpoint stays in the
// R59+ pool.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPDPDecisions_DBErrorHonest500(t *testing.T) {
	// Bad pool: connection-refused (nothing listens on port 1).
	pool, err := pgxpool.New(context.Background(),
		"postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&pool_max_conns=1&connect_timeout=2")
	if err != nil {
		t.Fatalf("bad pool construction failed: %v", err)
	}
	defer pool.Close()
	s := &HTTPServer{pdpRepo: NewPDPRepo(pool)}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/policy/decisions", nil)
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { s.handlePDPDecisions(w, req); done <- w }()

	select {
	case w := <-done:
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("DB fault must surface 500, got %d body %s", w.Code, w.Body.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("handlePDPDecisions hung on unreachable pool")
	}
}
