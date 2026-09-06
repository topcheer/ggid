package service

// (#355 R167) regression: identity 5xx must NOT read as "user does not
// exist". The old getUserByExactParam collapsed every non-200 into
// (nil, nil), so during any LB 503 window ForgotPassword / magic-link /
// verify-email silently no-oped with a misleading "user not found" log.
// 503 -> error; 404 -> (nil, nil) true not-found.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestGetUser_5xxPropagates404IsNotFound(t *testing.T) {
	const tenant = "11111111-1111-1111-1111-111111111111"

	mk := func(status int) *HTTPIdentityClient {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]any{"users": []any{}})
		}))
		t.Cleanup(srv.Close)
		return NewHTTPIdentityClient(srv.URL)
	}
	tid := uuid.MustParse(tenant)
	// An email identifier routes through getUserByExactParam (the fixed
	// path); a UUID would take the GetUserByID path fixed back in R163.
	const email = "outage-probe@example.com"

	t.Run("503 outage propagates as error", func(t *testing.T) {
		c := mk(http.StatusServiceUnavailable)
		u, err := c.GetUser(context.Background(), tid, email)
		if err == nil {
			t.Fatalf("5xx must surface an error, got user=%v err=nil", u)
		}
		if u != nil {
			t.Fatalf("no user on outage, got %v", u)
		}
	})
	t.Run("403 relay-reject propagates as error", func(t *testing.T) {
		// (#356 R168) RelayAuthPathOnly rejects HMAC mismatch with 403 on
		// this route - must NOT read as "user does not exist".
		c := mk(http.StatusForbidden)
		u, err := c.GetUser(context.Background(), tid, email)
		if err == nil {
			t.Fatalf("403 must surface an error, got user=%v err=nil", u)
		}
		if u != nil {
			t.Fatalf("no user on 403, got %v", u)
		}
	})
	t.Run("404 stays not-found", func(t *testing.T) {
		c := mk(http.StatusNotFound)
		u, err := c.GetUser(context.Background(), tid, email)
		if err != nil {
			t.Fatalf("404 is a true not-found: (nil,nil), got err=%v", err)
		}
		if u != nil {
			t.Fatalf("expected nil user, got %v", u)
		}
	})
	t.Run("410 gone stays not-found", func(t *testing.T) {
		c := mk(http.StatusGone)
		u, err := c.GetUser(context.Background(), tid, email)
		if err != nil || u != nil {
			t.Fatalf("410 is not-found (nil,nil), got user=%v err=%v", u, err)
		}
	})
}
