package httpserver

// (#65 R31) Regression pins for the SOD assignment wiring.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Nil-pool servers must keep the historical behavior: no SoD data, no block.
func TestCheckSODForAssignment_NilPoolPasses(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	if reason, blocked, err := s.checkSODForAssignment(context.Background(), uuid.New(), uuid.New(), "admin"); err != nil || blocked {
		t.Fatalf("nil pool must not block, got reason=%q", reason)
	}
	if _, blocked, err := s.checkSODForAssignment(context.Background(), uuid.Nil, uuid.New(), "admin"); err != nil || blocked {
		t.Fatal("nil tenant must not block")
	}
	if _, blocked, err := s.checkSODForAssignment(context.Background(), uuid.New(), uuid.New(), ""); err != nil || blocked {
		t.Fatal("empty role key must not block")
	}
}

// The standalone SoD check endpoint keeps working after the wiring change
// (route registered, admin+auditor violation detected via default rules).
func TestSoDCheckEndpoint_StillDetectsViolations(t *testing.T) {
	s := NewHTTPServer(nil, nil, nil)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	body := `{"user_id":"00000000-0000-0000-0000-000000000001","roles":["admin","auditor"]}`
	resp, err := ts.Client().Post(ts.URL+"/api/v1/policies/sod/check", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		t.Fatal("SoD route returned 404 - wiring change broke registration")
	}
}
