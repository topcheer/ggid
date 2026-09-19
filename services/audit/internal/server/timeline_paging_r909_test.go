package httpserver

// (#909 R43) Happy-path pin: the timeline reconstruction must map REAL
// events from the store (not the pre-R42 fabricated script) and must
// traverse pages - svc.ListEvents silently clamps pageSize>500 to 50, so
// the old single call with 10000 only ever fetched page one.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
)

// timelineFakeRepo embeds AuditRepo (unimplemented methods panic) and only
// implements List, paging over seeded events exactly like the pg repo:
// limit/offset window + authoritative total.
type timelineFakeRepo struct {
	service.AuditRepo
	events []*domain.AuditEvent
	calls  int
}

func (f *timelineFakeRepo) List(ctx context.Context, filter domain.ListFilter, limit, offset int) ([]*domain.AuditEvent, int, error) {
	f.calls++
	if limit > 500 {
		limit = 500 // mirror the pg repo LIMIT cap
	}
	out := []*domain.AuditEvent{}
	for i := offset; i < len(f.events) && len(out) < limit; i++ {
		e := f.events[i]
		if filter.ActorID != nil && e.ActorID != nil && *e.ActorID != *filter.ActorID {
			continue
		}
		out = append(out, e)
	}
	return out, len(f.events), nil
}

func TestTimelineReconstruct_RealEventsPaging_R909(t *testing.T) {
	tenant := uuid.MustParse("00000000-0000-0000-0000-000000000009")
	actor := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	other := uuid.MustParse("00000000-0000-0000-0000-000000000002")

	mk := func(id uuid.UUID, action string, res domain.EventResult) *domain.AuditEvent {
		return &domain.AuditEvent{
			TenantID: tenant, ActorID: &id, Action: action,
			Result: res, CreatedAt: time.Now().UTC(),
		}
	}
	// 600 events for the actor: forces a second page (500-page cap) and
	// proves the offset math does not skip events 50..499.
	seed := []*domain.AuditEvent{}
	for i := 0; i < 600; i++ {
		seed = append(seed, mk(actor, "user.login", domain.ResultSuccess))
	}
	seed = append(seed, mk(other, "user.login", domain.ResultSuccess)) // other actor: filtered out
	seed = append(seed, mk(actor, "role.assign", domain.ResultDenied)) // warning-severity probe

	repo := &timelineFakeRepo{events: seed}
	s := &HTTPServer{svc: service.NewAuditService(repo)}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/timeline/reconstruct",
		strings.NewReader(`{"user_id":"`+actor.String()+`"}`))
	req.Header.Set("X-Tenant-ID", tenant.String())
	w := httptest.NewRecorder()
	s.handleTimelineReconstruct(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", w.Code, w.Body.String())
	}

	var got struct {
		Events    []map[string]any `json:"ordered_events"`
		Chain     []string         `json:"correlation_chain"`
		Gaps      []map[string]any `json:"gaps_detected"`
		Anomalies []map[string]any `json:"anomaly_windows"`
		Count     int              `json:"event_count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("bad JSON: %v body=%s", err, w.Body.String())
	}
	// 600 own events survive the page split; the other actor is filtered;
	// the denied role.assign maps to warning severity.
	if got.Count != 601 || len(got.Events) != 601 {
		t.Fatalf("want 601 events (paged 500+101), got count=%d len=%d", got.Count, len(got.Events))
	}
	if repo.calls < 2 {
		t.Fatalf("expected multi-page traversal (calls>=2), got %d", repo.calls)
	}
	last := got.Events[len(got.Events)-1]
	if last["event_type"] != "role.assign" || last["severity"] != "warning" {
		t.Fatalf("last event should be denied role.assign/warning, got %v", last)
	}
	// Derived analytics stay honest empty ARRAYS (JSON []), never null and
	// never the pre-R42 fabricated defaults.
	if got.Gaps == nil || got.Anomalies == nil {
		t.Fatal("gaps/anomalies must serialize as [] not null")
	}
	if len(got.Chain) != 601 {
		t.Fatalf("chain length mismatch: %d", len(got.Chain))
	}
}
