package server

// (#956 R58) trusted-devices list folded memMapRepo read errors into a
// fake-empty 200 (rows, _ = ...). #949 canon: honest 500. Bad pool =
// 127.0.0.1:1 connection refused.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTrustedDevicesDBErrorNotFoldedToEmpty200_r956(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Skipf("cannot construct bad pool: %v", err)
	}
	t.Cleanup(pool.Close)

	h := &Handler{memMapRepo: NewAuthMemoryMapRepo(pool)}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/me/trusted-devices", nil)
	req.Header.Set("X-Scopes", "tenant:admin") // admin arm: ListJSONLimit -> bad pool error
	w := httptest.NewRecorder()
	h.handleTrustedDevices(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500 (body: %s)", w.Code, w.Body.String())
	}
}
