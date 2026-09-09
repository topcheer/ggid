package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDefaultSeverityRouting(t *testing.T) {
	tests := []struct {
		severity string
		minChans int
	}{
		{"critical", 5},
		{"high", 2},
		{"medium", 1},
		{"low", 1},
		{"unknown", 1},
	}
	for _, tt := range tests {
		channels := DefaultSeverityRouting(tt.severity)
		if len(channels) < tt.minChans {
			t.Errorf("%s: expected >= %d channels, got %d", tt.severity, tt.minChans, len(channels))
		}
	}
}

func TestNotificationRepo_NilPool(t *testing.T) {
	repo := newNotificationRepo(nil)
	rules, err := repo.ListRules(nil, "")
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(rules) != 0 {
		t.Error("nil pool should return empty")
	}
	log, err := repo.ListLog(nil, "", 10) // (#275 R111) tenant-scoped
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(log) != 0 {
		t.Error("nil pool should return empty")
	}
}

func TestNotificationRepo_CreateRuleNilPool(t *testing.T) {
	repo := newNotificationRepo(nil)
	rule := &NotificationRule{Severity: "high", Channels: []NotificationChannel{ChSlack}}
	if err := repo.CreateRule(nil, rule); err != nil {
		t.Errorf("nil pool should not error: %v", err)
	}
}

func TestNotificationChannel_Constants(t *testing.T) {
	if ChEmail != "email" {
		t.Error("email mismatch")
	}
	if ChSlack != "slack" {
		t.Error("slack mismatch")
	}
	if ChPagerDuty != "pagerduty" {
		t.Error("pagerduty mismatch")
	}
}

// (#301 R123) regression: the notification rules write end must refuse
// non-admin scope (R111 gated only the read end).
func TestNotificationRules_NoAdminScope_Forbidden(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/rules", nil)
	w := httptest.NewRecorder()
	h.handleNotificationRules(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("expected 403 without admin scope, got %d", w.Code)
	}
}

// (#451 R239 sa-108) the function-level admin gate (#301) already covers
// GET; the residual gap was an ADMIN WITHOUT tenant ctx falling back to
// the global (tenant_id IS NULL) cross-tenant rule set - the GET branch
// now requires ctx (401) instead of best-effort "".
func TestNotificationRules_GetGates(t *testing.T) {
	h := &HTTPHandler{}
	// non-admin (no scopes): function-level 403 fires first
	req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications/rules", nil)
	w := httptest.NewRecorder()
	h.handleNotificationRules(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin: got %d want 403", w.Code)
	}
	// admin without tenant ctx: GET branch 401 (no more global fallback)
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/notifications/rules", nil)
	req2.Header.Set("X-Scopes", "tenant:admin")
	w2 := httptest.NewRecorder()
	h.handleNotificationRules(w2, req2)
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("admin no-ctx: got %d want 401 (no global fallback)", w2.Code)
	}
}
