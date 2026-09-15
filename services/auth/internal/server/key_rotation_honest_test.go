package server

// (#54 R28) Regression: key rotation must fail honestly on DB errors instead
// of fabricating a successful "rotated" entry, and the repo rotation must be
// a single transaction.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func lazyDeadPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	// Lazy pool pointing at a closed port: construction succeeds without
	// dialing; any use fails fast (connection refused on loopback).
	p, err := pgxpool.New(context.Background(), "postgres://ggid:ggid@127.0.0.1:1/ggid?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Skipf("cannot construct lazy pool: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestKeyRotationRepo_RotateDBFailure_HonestError(t *testing.T) {
	repo := newKeyRotationRepo(lazyDeadPool(t))
	entry, err := repo.Rotate(context.Background(), "jwt_signing", 7)
	if err == nil {
		t.Fatal("DB failure must return an error, not a fabricated entry")
	}
	if entry != nil {
		t.Fatalf("no entry expected on failure, got %+v", entry)
	}
}

func TestHandleKeyRotate_NilRepo_ServiceUnavailable(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/keys/rotate/jwt_signing", nil)
	req.Header.Set("X-Scopes", "platform:admin") // (R487) rotate now requires platform scope
	w := httptest.NewRecorder()
	h.handleKeyRotate(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 with no rotation store, got %d", w.Code)
	}
}

func TestHandleKeyRotate_DBFailure_InternalError(t *testing.T) {
	h := &Handler{keyRotationRepo: newKeyRotationRepo(lazyDeadPool(t))}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/keys/rotate/jwt_signing", nil)
	req.Header.Set("X-Scopes", "platform:admin") // (R487) rotate now requires platform scope
	w := httptest.NewRecorder()
	h.handleKeyRotate(w, req)
	// (#54) Previously fabricated entry + 200 "rotated" on DB failure.
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on rotation failure, got %d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "rotated") {
		t.Fatal("must not report rotated status on failure")
	}
}

func TestHandleKeyList_NilRepo_ServiceUnavailable(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/keys", nil)
	req.Header.Set("X-Scopes", "platform:admin") // (#456) gate precedes repo check
	w := httptest.NewRecorder()
	h.handleKeyList(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 with no rotation store, got %d", w.Code)
	}
}

func TestHandleKeyHistory_NilRepo_ServiceUnavailable(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/keys/history", nil)
	req.Header.Set("X-Scopes", "platform:admin") // (#456) gate precedes repo check
	w := httptest.NewRecorder()
	h.handleKeyHistory(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 with no rotation store, got %d", w.Code)
	}
}
