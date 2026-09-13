package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPanicRecovery(t *testing.T) {
	h := PanicRecovery(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("test panic")
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/test", nil)
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestPanicRecovery_NoPanic(t *testing.T) {
	h := PanicRecovery(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/test", nil)
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/test", nil)
	h.ServeHTTP(rr, req)

	checks := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
	}
	for header, expected := range checks {
		if got := rr.Header().Get(header); got != expected {
			t.Errorf("header %s = %q, want %q", header, got, expected)
		}
	}
}

func TestRequestID_GeneratesNew(t *testing.T) {
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := FromContext(r.Context())
		if id == "" {
			t.Error("expected non-empty request ID in context")
		}
		w.WriteHeader(http.StatusOK)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/test", nil)
	h.ServeHTTP(rr, req)

	if rr.Header().Get("X-Request-ID") == "" {
		t.Error("expected X-Request-ID header in response")
	}
}

func TestRequestID_PreservesExisting(t *testing.T) {
	existingID := "test-id-123"
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := FromContext(r.Context())
		if id != existingID {
			t.Errorf("expected %q, got %q", existingID, id)
		}
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("X-Request-ID", existingID)
	h.ServeHTTP(rr, req)
}

func TestRequestLogger(t *testing.T) {
	h := RequestLogger(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/users", nil)
	h.ServeHTTP(rr, req)

	// Should not panic, should pass through status code
	if rr.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rr.Code)
	}
}

func TestServiceChain(t *testing.T) {
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		id := FromContext(r.Context())
		if id == "" {
			t.Error("expected request ID in context from chain")
		}
		w.WriteHeader(http.StatusOK)
	})

	chain := ServiceChain(handler)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/test", nil)
	chain.ServeHTTP(rr, req)

	if !called {
		t.Error("handler was not called")
	}
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
	// Security headers should be set
	if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("expected security headers from chain")
	}
}

func TestServiceChain_PanicRecovery(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("chain test")
	})

	chain := ServiceChain(handler)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/test", nil)
	chain.ServeHTTP(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 from panic recovery in chain, got %d", rr.Code)
	}
}

func TestFromContext_Empty(t *testing.T) {
	id := FromContext(context.Background())
	if id != "" {
		t.Errorf("expected empty string, got %q", id)
	}
}

// (#570 E2 R325) HSTS X-Forwarded-Proto gate: only honored from
// private-network remotes (twin parity with gateway security_headers).
func TestIsPrivateRemoteAddr_R325(t *testing.T) {
	for _, yes := range []string{"10.0.0.1:1", "192.168.1.1:1", "172.16.0.1:1", "172.31.9.9:1", "127.0.0.1:1", "::1"} {
		if !isPrivateRemoteAddr(yes) {
			t.Errorf("%s should be private (#570 E2 R325)", yes)
		}
	}
	for _, no := range []string{"8.8.8.8:1", "172.32.0.1:1", "1.2.3.4:1"} {
		if isPrivateRemoteAddr(no) {
			t.Errorf("%s should NOT be private (#570 E2 R325)", no)
		}
	}
}
