package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func TestBuildPhases_Joiner(t *testing.T) {
	phases := buildPhases("joiner")
	if len(phases) != 4 {
		t.Fatalf("expected 4 phases, got %d", len(phases))
	}
	if phases[0].Name != "create_account" {
		t.Errorf("expected first phase create_account, got %s", phases[0].Name)
	}
	if phases[3].Name != "mfa_enroll_guide" {
		t.Errorf("expected last phase mfa_enroll_guide, got %s", phases[3].Name)
	}
}

func TestBuildPhases_Mover(t *testing.T) {
	phases := buildPhases("mover")
	if len(phases) != 3 {
		t.Fatalf("expected 3 phases, got %d", len(phases))
	}
	if phases[0].Name != "recalc_permissions" {
		t.Errorf("expected first phase recalc_permissions, got %s", phases[0].Name)
	}
}

func TestBuildPhases_Leaver(t *testing.T) {
	phases := buildPhases("leaver")
	if len(phases) != 4 {
		t.Fatalf("expected 4 phases, got %d", len(phases))
	}
	if phases[0].Name != "disable_account" {
		t.Errorf("expected first phase disable_account, got %s", phases[0].Name)
	}
	if phases[3].Name != "archive_audit" {
		t.Errorf("expected last phase archive_audit, got %s", phases[3].Name)
	}
}

func TestTriggerToEventType(t *testing.T) {
	cases := map[string]string{
		"joiner": "user.created",
		"mover":  "user.role_changed",
		"leaver": "user.deleted",
		"":       "",
	}
	for trigger, expected := range cases {
		if got := triggerToEventType(trigger); got != expected {
			t.Errorf("triggerToEventType(%q) = %q, want %q", trigger, got, expected)
		}
	}
}

func TestJMLOrchestrate_InvalidTrigger(t *testing.T) {
	h := &HTTPHandler{}
	tenantID := uuid.New()
	tc := &ggidtenant.Context{TenantID: tenantID}

	body := `{"user_id":"` + uuid.New().String() + `","trigger":"invalid"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/lifecycle/orchestrate", io.NopCloser(strings.NewReader(body)))
	req.Header.Set("X-Scopes", "tenant:admin") // (#260 R105) admin gate
	req = req.WithContext(ggidtenant.WithContext(req.Context(), tc))

	rr := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid trigger, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestJMLOrchestrate_InvalidUserID(t *testing.T) {
	h := &HTTPHandler{}
	tenantID := uuid.New()
	tc := &ggidtenant.Context{TenantID: tenantID}

	body := `{"user_id":"not-a-uuid","trigger":"joiner"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/lifecycle/orchestrate", io.NopCloser(strings.NewReader(body)))
	req.Header.Set("X-Scopes", "tenant:admin") // (#260 R105) admin gate
	req = req.WithContext(ggidtenant.WithContext(req.Context(), tc))

	rr := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid user_id, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestJMLOrchestrate_Joiner_FallbackSuccess(t *testing.T) {
	// With nil engine and nil pool, phases execute via fallback path.
	h := &HTTPHandler{}
	tenantID := uuid.New()
	userID := uuid.New()
	tc := &ggidtenant.Context{TenantID: tenantID}

	body := `{"user_id":"` + userID.String() + `","trigger":"joiner","user_attrs":{"department":"engineering"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/lifecycle/orchestrate", io.NopCloser(strings.NewReader(body)))
	req.Header.Set("X-Scopes", "tenant:admin") // (#260 R105) admin gate
	req = req.WithContext(ggidtenant.WithContext(req.Context(), tc))

	rr := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var run JMLOrchestration
	if err := json.Unmarshal(rr.Body.Bytes(), &run); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	if run.Trigger != "joiner" {
		t.Errorf("expected trigger joiner, got %s", run.Trigger)
	}
	if run.Status != "completed" {
		t.Errorf("expected status completed, got %s", run.Status)
	}
	if len(run.Phases) != 4 {
		t.Errorf("expected 4 phases, got %d", len(run.Phases))
	}
	if run.UserID != userID.String() {
		t.Errorf("expected user_id %s, got %s", userID.String(), run.UserID)
	}
}

func TestJMLOrchestrate_Leaver_FallbackSuccess(t *testing.T) {
	h := &HTTPHandler{}
	tenantID := uuid.New()
	userID := uuid.New()
	tc := &ggidtenant.Context{TenantID: tenantID}

	body := `{"user_id":"` + userID.String() + `","trigger":"leaver"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/lifecycle/orchestrate", io.NopCloser(strings.NewReader(body)))
	req.Header.Set("X-Scopes", "tenant:admin") // (#260 R105) admin gate
	req = req.WithContext(ggidtenant.WithContext(req.Context(), tc))

	rr := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var run JMLOrchestration
	if err := json.Unmarshal(rr.Body.Bytes(), &run); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if run.Status != "completed" {
		t.Errorf("expected completed, got %s", run.Status)
	}
	if len(run.Phases) != 4 {
		t.Fatalf("expected 4 phases, got %d", len(run.Phases))
	}
}

func TestJMLOrchestrate_GetStatus_NotFound(t *testing.T) {
	h := &HTTPHandler{}
	tenantID := uuid.New()
	tc := &ggidtenant.Context{TenantID: tenantID}

	// (#1001 R77) the GET leg is now admin-gated and tenant-scoped like the
	// POST leg; unknown ids still answer 404.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/lifecycle/orchestrate/nonexistent", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req = req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	rr := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestJMLOrchestrate_GetStatus_GateAndTenant(t *testing.T) {
	h := &HTTPHandler{}

	// (#1001 R77) no admin scope -> 403 (the GET leg used to run before
	// the #260 gate and leak any tenant's run to any authenticated caller).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/lifecycle/orchestrate/whatever", nil)
	rr := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("GET without admin scope: expected 403, got %d", rr.Code)
	}

	// Admin scope but no tenant context -> 400.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/identity/lifecycle/orchestrate/whatever", nil)
	req2.Header.Set("X-Scopes", "tenant:admin")
	rr2 := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr2, req2)
	if rr2.Code != http.StatusBadRequest {
		t.Errorf("GET without tenant context: expected 400, got %d", rr2.Code)
	}
}

func TestJMLOrchestrate_GetStatus_CrossTenant404(t *testing.T) {
	h := &HTTPHandler{}
	otherTenant := uuid.New()

	// Seed a run owned by a different tenant.
	jmlOrchMu.Lock()
	jmlOrchStore["jml-crosstenant"] = &JMLOrchestration{
		ID:        "jml-crosstenant",
		TenantID:  otherTenant.String(),
		Status:    "completed",
		CreatedAt: time.Now().UTC(),
	}
	pruneJMLStoreLocked()
	jmlOrchMu.Unlock()
	t.Cleanup(func() {
		jmlOrchMu.Lock()
		delete(jmlOrchStore, "jml-crosstenant")
		jmlOrchMu.Unlock()
	})

	tc := &ggidtenant.Context{TenantID: uuid.New()}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/identity/lifecycle/orchestrate/jml-crosstenant", nil)
	req.Header.Set("X-Scopes", "tenant:admin")
	req = req.WithContext(ggidtenant.WithContext(req.Context(), tc))
	rr := httptest.NewRecorder()
	h.handleJMLOrchestrate(rr, req)

	// (#1001 R77) cross-tenant ids answer 404: existence is not leaked.
	if rr.Code != http.StatusNotFound {
		t.Errorf("cross-tenant GET: expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestJMLStore_PruneBounds(t *testing.T) {
	// (#1001 R77) the store is bounded at maxJMLRuns.
	jmlOrchMu.Lock()
	saved := jmlOrchStore
	jmlOrchStore = make(map[string]*JMLOrchestration)
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < maxJMLRuns+50; i++ {
		jmlOrchStore[fmt.Sprintf("run-%d", i)] = &JMLOrchestration{
			ID:        fmt.Sprintf("run-%d", i),
			Status:    "completed",
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		}
	}
	pruneJMLStoreLocked()
	size := len(jmlOrchStore)
	jmlOrchStore = saved
	jmlOrchMu.Unlock()

	if size != maxJMLRuns {
		t.Errorf("expected store bounded at %d, got %d", maxJMLRuns, size)
	}
}
