package middleware

// (#132 R54) Regression: a runtime session-store error during revocation
// must be 503, not 404 "session not found" - the previously collapsed
// err!=nil||!isMember branch told clients the session was already gone
// while it stayed live.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

func TestSessionRevoke_StoreError_Is503(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := goredis.NewClient(&goredis.Options{Addr: mr.Addr()})
	defer rdb.Close()

	sm := NewSessionManager(rdb)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("next must not run on store failure")
	})
	h := sm.SessionRevokeHandler(next)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/sessions/11111111-2222-4333-8444-555555555555", nil)
	ctx := context.WithValue(req.Context(), UserIDKey, uuid.New().String())
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	// Simulate a runtime Redis failure AFTER the manager was constructed:
	// the pre-fix branch answered this with 404 "session not found".
	mr.Close()

	h.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("store error during revoke: got %d want 503 (#132)", w.Code)
	}
}
