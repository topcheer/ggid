package httpserver

// (#119 R50) Regression: incident create field caps, timestamp persistence
// round-trip, and resolve double-resolve guard.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIncidentCreate_FieldCaps(t *testing.T) {
	s := &HTTPServer{}
	cases := []struct {
		name string
		body string
	}{
		{"long-title", `{"title":"` + strings.Repeat("x", 256) + `"}`},
		{"long-description", `{"title":"t","description":"` + strings.Repeat("x", 10<<10+1) + `"}`},
		{"bad-severity", `{"title":"t","severity":"apocalyptic"}`},
		{"bad-type", `{"title":"t","type":"weird_custom_type"}`},
		{"too-many-users", `{"title":"t","affected_users":[` + strings.TrimSuffix(strings.Repeat(`"u",`, 101), ",") + `]}`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/incidents", strings.NewReader(tc.body))
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		w := httptest.NewRecorder()
		s.handleIncidents(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d want 400 (#119)", tc.name, w.Code)
		}
	}
}

func TestIncidentTimestamps_RoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(0)
	resolved := now.Add(time.Hour)
	inc := &SecurityIncident{
		ID: "i1", TenantID: "t1", Status: "resolved",
		Title: "t", CreatedAt: now, ResolvedAt: &resolved,
	}
	m := incidentToMap(inc)
	back := mapToIncident(m)
	if back.CreatedAt.IsZero() {
		t.Error("created_at lost in round-trip (#119)")
	}
	if back.ResolvedAt == nil || back.ResolvedAt.Unix() != resolved.Unix() {
		t.Errorf("resolved_at lost in round-trip: got %v want %v (#119)", back.ResolvedAt, resolved)
	}
}

// (#534 A1 R309) malformed incident IDs must answer 400 at the parse gate
// (handleEventByID canon) instead of a wasted DB round-trip and a 500.
func TestIncidentTimeline_MalformedIDRejected_R309(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/incidents/not-a-uuid/timeline", nil)
	rr := httptest.NewRecorder()
	s.handleIncidentTimeline(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("malformed incident id must answer 400, got %d (#534 A1 R309)", rr.Code)
	}
}

// (#552 C7 R318) Type now has an allowlist mirroring the sibling Severity
// check ("other" is the escape hatch); arbitrary strings are rejected 400.
func TestIncidentCreate_TypeAllowlist_R318(t *testing.T) {
	s := &HTTPServer{}
	// Valid taxonomy entry is accepted (pool nil -> memory path, 201).
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/incidents", strings.NewReader(`{"title":"t","type":"phishing"}`))
	req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w := httptest.NewRecorder()
	s.handleIncidents(w, req)
	if w.Code != http.StatusCreated {
		t.Errorf("valid type: got %d want 201 (#552 C7 R318): %s", w.Code, w.Body.String())
	}
	// Empty type still defaults to anomaly (accepted).
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/audit/incidents", strings.NewReader(`{"title":"t"}`))
	req2.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
	w2 := httptest.NewRecorder()
	s.handleIncidents(w2, req2)
	if w2.Code != http.StatusCreated {
		t.Errorf("default type: got %d want 201 (#552 C7 R318): %s", w2.Code, w2.Body.String())
	}
}
