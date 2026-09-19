package httpserver

// (#912/#913 R43) Regression pins:
//   - isolation-check: the old body fed an EMPTY ListFilter into
//     svc.ListEvents (TenantID=uuid.Nil -> always InvalidArgument), so the
//     check never ran and the endpoint answered a perpetual status:"pass"
//     with a hardcoded rls_enabled:true. Must stay honest 501.
//   - export: documented "up to 10,000 events" but a single ListEvents
//     call (silent pageSize>500->50 clamp) exported exactly 50. Must
//     traverse pages.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
)

func TestIsolationCheck_Honest501_R912(t *testing.T) {
	s := &HTTPServer{svc: nil}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/isolation-check", nil)
	w := httptest.NewRecorder()
	s.handleIsolationCheck(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("want 501, got %d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, `"pass"`) || strings.Contains(body, "rls_enabled") {
		t.Fatalf("fabricated pass/rls payload leaked: %s", body)
	}
	// Method gate still applies.
	w2 := httptest.NewRecorder()
	s.handleIsolationCheck(w2, httptest.NewRequest(http.MethodPost, "/api/v1/audit/isolation-check", nil))
	if w2.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: want 405, got %d", w2.Code)
	}
}

func TestExport_TraversesPages_R913(t *testing.T) {
	tenant := uuid.MustParse("00000000-0000-0000-0000-000000000009")
	seed := []*domain.AuditEvent{}
	for i := 0; i < 620; i++ {
		id := uuid.MustParse(fmt.Sprintf("00000000-0000-0000-0000-%012d", i+1))
		seed = append(seed, &domain.AuditEvent{
			ID: id, TenantID: tenant, Action: "user.login",
			Result: domain.ResultSuccess, CreatedAt: time.Now().UTC(),
		})
	}
	repo := &timelineFakeRepo{events: seed}
	s := &HTTPServer{svc: service.NewAuditService(repo)}

	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/audit/export?format=json", nil)
	req.Header.Set("X-Tenant-ID", tenant.String())
	w := httptest.NewRecorder()
	s.handleExport(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", w.Code, w.Body.String())
	}
	// 620 events must survive the 500-per-page split: the pre-R43 single
	// call exported exactly 50. Distinct-ID set rules out overlap+loss
	// pairs that a raw occurrence count cannot distinguish (sa-48 note 2).
	var payload struct {
		Events []map[string]any `json:"events"`
		Total  int              `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("bad export JSON: %v", err)
	}
	if len(payload.Events) != 620 || payload.Total != 620 {
		t.Fatalf("export must contain all 620 events across pages, got len=%d total=%d", len(payload.Events), payload.Total)
	}
	ids := map[string]bool{}
	for _, e := range payload.Events {
		if id, ok := e["id"].(string); ok {
			ids[id] = true
		}
	}
	if len(ids) != 620 {
		t.Fatalf("distinct event ids must be 620 (no overlap/loss), got %d", len(ids))
	}
	if repo.calls < 2 {
		t.Fatalf("expected multi-page traversal (calls>=2), got %d", repo.calls)
	}
}
