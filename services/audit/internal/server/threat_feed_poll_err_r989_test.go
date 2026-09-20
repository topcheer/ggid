package httpserver

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
)

// (#989 R69) pin: pollThreatEvents must PROPAGATE the ListEvents error to
// the caller loop. The pre-fix body was `if err != nil || len(auditEvents) == 0
// { return nil }` — DB outages kept the SSE stream "connected" while silently
// delivering nothing (zero logs, no throttled warn), and the caller advanced
// lastCheck unconditionally, permanently losing events produced during the
// outage. Leg 1: error propagates. Leg 2: empty result is nil,nil not an error.
func TestPollThreatEvents_ErrorPropagated_r989(t *testing.T) {
	repo := &mockRepo{events: nil, stats: defaultStats(), listErr: errors.New("db connection refused")}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	req := httptest.NewRequest("GET", "/api/v1/audit/threat-feed/stream", nil)
	evts, err := srv.pollThreatEvents(req, testTenantID, time.Now().UTC().Add(-time.Minute))
	if err == nil {
		t.Fatal("expected ListEvents error to propagate, got nil")
	}
	if evts != nil {
		t.Fatalf("expected nil events on error, got %d", len(evts))
	}
}

func TestPollThreatEvents_EmptyIsNotError_r989(t *testing.T) {
	srv := newTestServer(nil, nil)

	req := httptest.NewRequest("GET", "/api/v1/audit/threat-feed/stream", nil)
	evts, err := srv.pollThreatEvents(req, testTenantID, time.Now().UTC().Add(-time.Minute))
	if err != nil {
		t.Fatalf("empty result must not be an error, got %v", err)
	}
	_ = evts
}

// Leg 2b: failure events surface as high-severity threats (guards the
// events-building leg that the signature change touched).
func TestPollThreatEvents_FailureEventsSurface_r989(t *testing.T) {
	actorID := uuid.New()
	evts := []*domain.AuditEvent{
		{ID: uuid.New(), TenantID: testTenantID, ActorType: domain.ActorUser, ActorID: &actorID,
			ActorName: "admin", Action: "login", Result: domain.ResultFailure,
			CreatedAt: time.Now().UTC().Add(-5 * time.Second), IPAddress: "192.168.1.9"},
	}
	repo := &mockRepo{events: evts, stats: defaultStats()}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	req := httptest.NewRequest("GET", "/api/v1/audit/threat-feed/stream", nil)
	got, err := srv.pollThreatEvents(req, testTenantID, time.Now().UTC().Add(-time.Minute))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 || got[0].Type != "login" || got[0].Severity != "high" {
		t.Fatalf("expected 1 high-severity failure event, got %+v", got)
	}
}
