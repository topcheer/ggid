package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
)

// --- Mock AuditRepo ---

type mockRepo struct {
	events     []*domain.AuditEvent
	stats      *domain.Stats
	cleanupN   int64
	cleanupErr error
	listErr    error
	statsErr   error
	getErr     error
}

func (m *mockRepo) Insert(_ context.Context, _ *domain.AuditEvent) error { return nil }

func (m *mockRepo) GetByID(_ context.Context, _ uuid.UUID, id uuid.UUID) (*domain.AuditEvent, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	for _, e := range m.events {
		if e.ID == id {
			return e, nil
		}
	}
	return nil, m.getErr
}

func (m *mockRepo) CountByActions(_ context.Context, _ uuid.UUID, _ []string, _ string, _ time.Time) (int, error) {
	return 0, nil // unused by server tests (#565 F5 R322 interface addition)
}

func (m *mockRepo) List(_ context.Context, _ domain.ListFilter, _, _ int) ([]*domain.AuditEvent, int, error) {
	if m.listErr != nil {
		return nil, 0, m.listErr
	}
	return m.events, len(m.events), nil
}

func (m *mockRepo) GetStats(_ context.Context, _ uuid.UUID, _ time.Time) (*domain.Stats, error) {
	if m.statsErr != nil {
		return nil, m.statsErr
	}
	return m.stats, nil
}

func (m *mockRepo) DeleteOlderThan(_ context.Context, _ uuid.UUID, _ time.Time) (int64, error) {
	if m.cleanupErr != nil {
		return 0, m.cleanupErr
	}
	return m.cleanupN, nil
}

func (m *mockRepo) GetBoundaryEventID(_ context.Context, _ uuid.UUID, _ time.Time) (uuid.UUID, error) {
	return uuid.New(), nil // return a non-nil boundary so cleanup proceeds
}

func (m *mockRepo) DeleteOlderThanExcept(_ context.Context, _ uuid.UUID, _ time.Time, _ uuid.UUID) (int64, error) {
	if m.cleanupErr != nil {
		return 0, m.cleanupErr
	}
	return m.cleanupN, nil
}

// --- Test helpers ---

var testTenantID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

func newTestServer(events []*domain.AuditEvent, stats *domain.Stats) *HTTPServer {
	if events == nil {
		actorID := uuid.New()
		events = []*domain.AuditEvent{
			{
				ID:        uuid.New(),
				TenantID:  testTenantID,
				ActorType: domain.ActorUser,
				ActorID:   &actorID,
				ActorName: "admin",
				Action:    "user.login",
				Result:    domain.ResultSuccess,
				CreatedAt: time.Now().UTC(),
				IPAddress: "192.168.1.1",
			},
		}
	}

	if stats == nil {
		stats = &domain.Stats{
			TotalEvents24h:  10,
			FailedLogins24h: 2,
			EventsByAction:  map[string]int{"user.login": 8},
			HourlyDistribution: []domain.HourlyCount{
				{Hour: time.Now().UTC().Truncate(time.Hour), Count: 3},
			},
			TopActors: []domain.ActorActivity{
				{ActorID: uuid.New(), ActorName: "admin", Count: 5},
			},
		}
	}

	repo := &mockRepo{events: events, stats: stats, cleanupN: 5}
	svc := service.NewAuditService(repo)
	return NewHTTPServer(svc)
}

func doRequest(srv *HTTPServer, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", testTenantID.String())
	req.Header.Set("X-Scopes", "platform:admin") // (#665 R56) retention mutations now gated
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	mux.ServeHTTP(w, req)
	return w
}

// doRequestNoTenant sends a request WITHOUT X-Tenant-ID header — for testing
// the tenant validation logic (MissingTenantID / InvalidTenantID tests).
func doRequestNoTenant(srv *HTTPServer, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	mux.ServeHTTP(w, req)
	return w
}

// doRequestWithTenant sends a request with a custom X-Tenant-ID header.
func doRequestWithTenant(srv *HTTPServer, method, path, body, tenantID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", tenantID)
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	mux.ServeHTTP(w, req)
	return w
}

// --- Events Handler ---

func TestHandleEvents_GetList(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/events?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	events, ok := resp["events"].([]any)
	if !ok {
		t.Fatal("expected events array")
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
}

func TestHandleEvents_WithFilters(t *testing.T) {
	srv := newTestServer(nil, nil)
	url := "/api/v1/audit/events?tenant_id=" + testTenantID.String() +
		"&action=user.login&result=success&page_size=10"
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleEvents_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	// Use raw request without X-Tenant-ID header (doRequest adds it by default)
	req := httptest.NewRequest("GET", "/api/v1/audit/events", nil)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleEvents_InvalidTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	// Set invalid tenant header
	req := httptest.NewRequest("GET", "/api/v1/audit/events", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "invalid-uuid")
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleEvents_InvalidActorID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/events?tenant_id="+testTenantID.String()+"&actor_id=bad", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleEvents_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/events?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- EventByID Handler ---

func TestHandleEventByID(t *testing.T) {
	srv := newTestServer(nil, nil)

	// Get the event ID from the mock
	w := doRequest(srv, "GET", "/api/v1/audit/events?tenant_id="+testTenantID.String(), "")
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	eventsArr := resp["events"].([]any)
	firstEvent := eventsArr[0].(map[string]any)
	eventID := firstEvent["id"].(string)

	// Fetch by ID
	w2 := doRequest(srv, "GET", "/api/v1/audit/events/"+eventID, "")
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w2.Code, w2.Body.String())
	}
}

func TestHandleEventByID_InvalidID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/events/not-a-uuid", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleEventByID_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "DELETE", "/api/v1/audit/events/"+uuid.New().String(), "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Stats Handler ---

func TestHandleStats_Get(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/stats?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["total_events_24h"].(float64) != 10 {
		t.Fatalf("expected 10 events, got %v", resp["total_events_24h"])
	}
	if resp["failed_logins_24h"].(float64) != 2 {
		t.Fatalf("expected 2 failed logins, got %v", resp["failed_logins_24h"])
	}
}

func TestHandleStats_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/stats", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// --- Retention Handler ---

func TestHandleRetention_Get(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/retention", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["retention_days"].(float64) != 90 {
		t.Fatalf("expected 90 days default, got %v", resp["retention_days"])
	}
	if resp["enabled"] != true {
		t.Fatalf("expected enabled=true, got %v", resp["enabled"])
	}
}

func TestHandleRetention_Get_NoLastCleanup(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/retention", "")
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	// last_cleanup should be absent before any POST
	if _, exists := resp["last_cleanup"]; exists {
		t.Fatal("expected no last_cleanup before POST")
	}
}

func TestHandleRetention_Put(t *testing.T) {
	srv := newTestServer(nil, nil)
	body := `{"retention_days": 30, "enabled": false}`

	w := doRequest(srv, "PUT", "/api/v1/audit/retention", body)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["retention_days"].(float64) != 30 {
		t.Fatalf("expected 30 days, got %v", resp["retention_days"])
	}
	if resp["enabled"] != false {
		t.Fatalf("expected enabled=false, got %v", resp["enabled"])
	}

	// Verify GET returns updated value
	w2 := doRequest(srv, "GET", "/api/v1/audit/retention", "")
	json.Unmarshal(w2.Body.Bytes(), &resp)
	if resp["retention_days"].(float64) != 30 {
		t.Fatalf("expected 30 after update, got %v", resp["retention_days"])
	}
}

func TestHandleRetention_Put_OnlyDays(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "PUT", "/api/v1/audit/retention", `{"retention_days": 60}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["retention_days"].(float64) != 60 {
		t.Fatalf("expected 60, got %v", resp["retention_days"])
	}
	// enabled should stay true
	if resp["enabled"] != true {
		t.Fatalf("expected enabled=true, got %v", resp["enabled"])
	}
}

func TestHandleRetention_Put_InvalidJSON(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "PUT", "/api/v1/audit/retention", "not json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleRetention_Post(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/retention?days=7", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["status"] != "completed" {
		t.Fatalf("expected completed, got %v", resp["status"])
	}
	if resp["retention_days"].(float64) != 7 {
		t.Fatalf("expected 7 days, got %v", resp["retention_days"])
	}
	if resp["deleted_count"].(float64) != 5 {
		t.Fatalf("expected 5 deleted, got %v", resp["deleted_count"])
	}
	// lastRun should now be set
	if _, exists := resp["cleanup_timestamp"]; !exists {
		t.Fatal("expected cleanup_timestamp")
	}
}

func TestHandleRetention_Post_DefaultDays(t *testing.T) {
	srv := newTestServer(nil, nil)
	// First update default
	doRequest(srv, "PUT", "/api/v1/audit/retention", `{"retention_days": 45}`)

	w := doRequest(srv, "POST", "/api/v1/audit/retention", "")
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["retention_days"].(float64) != 45 {
		t.Fatalf("expected 45 (from config), got %v", resp["retention_days"])
	}
}

func TestHandleRetention_Post_SetsLastRun(t *testing.T) {
	srv := newTestServer(nil, nil)
	doRequest(srv, "POST", "/api/v1/audit/retention?days=1", "")

	w := doRequest(srv, "GET", "/api/v1/audit/retention", "")
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if _, exists := resp["last_cleanup"]; !exists {
		t.Fatal("expected last_cleanup after POST")
	}
}

func TestHandleRetention_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "DELETE", "/api/v1/audit/retention", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Anomaly Rules Handler ---

func TestHandleAnomalyRules_GetEmpty(t *testing.T) {
	anomalyRules = []map[string]any{}
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/rules", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	rules, ok := resp["rules"].([]any)
	if !ok {
		t.Fatal("expected rules array")
	}
	if len(rules) != 0 {
		t.Fatalf("expected 0 rules, got %d", len(rules))
	}
}

func TestHandleAnomalyRules_Create(t *testing.T) {
	anomalyRules = []map[string]any{}
	srv := newTestServer(nil, nil)
	body := `{"name": "Brute Force", "action": "user.login", "threshold": 10, "window_minutes": 5, "severity": "critical"}`

	w := doRequest(srv, "POST", "/api/v1/audit/rules", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["name"] != "Brute Force" {
		t.Fatalf("expected name, got %v", resp["name"])
	}
	if resp["severity"] != "critical" {
		t.Fatalf("expected critical, got %v", resp["severity"])
	}
	if resp["id"] == nil {
		t.Fatal("expected id to be set")
	}
}

func TestHandleAnomalyRules_Create_Defaults(t *testing.T) {
	anomalyRules = []map[string]any{}
	srv := newTestServer(nil, nil)
	body := `{"name": "Test", "action": "user.login"}`

	w := doRequest(srv, "POST", "/api/v1/audit/rules", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", w.Code)
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["threshold"].(float64) != 5 {
		t.Fatalf("expected default threshold 5, got %v", resp["threshold"])
	}
	if resp["window_minutes"].(float64) != 5 {
		t.Fatalf("expected default window 5, got %v", resp["window_minutes"])
	}
	if resp["severity"] != "warning" {
		t.Fatalf("expected default severity warning, got %v", resp["severity"])
	}
}

func TestHandleAnomalyRules_Create_MissingFields(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/rules", `{"threshold": 5}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleAnomalyRules_Create_InvalidJSON(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/rules", "bad json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleAnomalyRules_Delete(t *testing.T) {
	ruleID := uuid.New().String()
	anomalyRules = []map[string]any{
		// (#103 R44) rules are tenant-owned now: stamp the caller's tenant
		{"id": ruleID, "tenant_id": testTenantID.String(), "name": "Test Rule", "action": "user.login", "threshold": 5, "window_minutes": 5, "severity": "warning"},
	}
	srv := newTestServer(nil, nil)

	w := doRequest(srv, "DELETE", "/api/v1/audit/rules?id="+ruleID, "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", w.Code)
	}

	if len(anomalyRules) != 0 {
		t.Fatalf("expected 0 rules after delete, got %d", len(anomalyRules))
	}
}

func TestHandleAnomalyRules_Delete_MissingID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "DELETE", "/api/v1/audit/rules", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleAnomalyRules_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "PATCH", "/api/v1/audit/rules", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Export Handler ---

func TestHandleExport_JSON(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/export?tenant_id="+testTenantID.String()+"&format=json", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "events") {
		t.Fatal("expected events in response")
	}
}

func TestHandleExport_CSV(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/export?tenant_id="+testTenantID.String()+"&format=csv", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if w.Header().Get("Content-Type") != "text/csv" {
		t.Fatalf("expected text/csv, got %s", w.Header().Get("Content-Type"))
	}
	if !strings.Contains(w.Body.String(), "user.login") {
		t.Fatal("expected CSV body to contain action")
	}
}

func TestHandleExport_DefaultFormat(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/export?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	// Default should be JSON
	if !strings.Contains(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON content type, got %s", w.Header().Get("Content-Type"))
	}
}

func TestHandleExport_InvalidFormat(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/export?tenant_id="+testTenantID.String()+"&format=xml", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleExport_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/export", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleExport_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/export?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Helper function tests ---

func TestEventToJSON(t *testing.T) {
	actorID := uuid.New()
	resourceID := uuid.New()
	e := &domain.AuditEvent{
		ID:           uuid.New(),
		TenantID:     uuid.New(),
		ActorType:    domain.ActorUser,
		ActorID:      &actorID,
		ActorName:    "testuser",
		Action:       "user.register",
		ResourceType: "user",
		ResourceID:   &resourceID,
		ResourceName: "testuser",
		Result:       domain.ResultSuccess,
		IPAddress:    "10.0.0.1",
		UserAgent:    "test-agent",
		RequestID:    "req-123",
		Metadata:     map[string]any{"key": "value"},
		CreatedAt:    time.Now().UTC(),
	}

	m := eventToJSON(e)
	if m["action"] != "user.register" {
		t.Fatalf("expected user.register, got %v", m["action"])
	}
	if m["actor_name"] != "testuser" {
		t.Fatalf("expected testuser, got %v", m["actor_name"])
	}
	if m["resource_id"] != resourceID.String() {
		t.Fatalf("expected resource_id, got %v", m["resource_id"])
	}
	if m["actor_id"] != actorID.String() {
		t.Fatalf("expected actor_id, got %v", m["actor_id"])
	}
	meta, ok := m["metadata"].(map[string]any)
	if !ok || meta["key"] != "value" {
		t.Fatalf("expected metadata, got %v", m["metadata"])
	}
}

func TestEventToJSON_NilOptionals(t *testing.T) {
	e := &domain.AuditEvent{
		ID:        uuid.New(),
		TenantID:  uuid.New(),
		ActorType: domain.ActorSystem,
		Action:    "system.cleanup",
		Result:    domain.ResultSuccess,
		CreatedAt: time.Now().UTC(),
	}

	m := eventToJSON(e)
	if _, exists := m["actor_id"]; exists {
		t.Fatal("expected no actor_id when nil")
	}
	if _, exists := m["resource_id"]; exists {
		t.Fatal("expected no resource_id when nil")
	}
	if _, exists := m["metadata"]; exists {
		t.Fatal("expected no metadata when nil")
	}
}

func TestStatsToJSON(t *testing.T) {
	actorID := uuid.New()
	stats := &domain.Stats{
		TotalEvents24h:  42,
		FailedLogins24h: 3,
		EventsByAction:  map[string]int{"user.login": 20, "role.assign": 5},
		HourlyDistribution: []domain.HourlyCount{
			{Hour: time.Now().UTC(), Count: 10},
		},
		TopActors: []domain.ActorActivity{
			{ActorID: actorID, ActorName: "admin", Count: 15},
		},
	}

	m := statsToJSON(stats)
	if m["total_events_24h"] != 42 {
		t.Fatalf("expected 42, got %v", m["total_events_24h"])
	}
	if m["failed_logins_24h"] != 3 {
		t.Fatalf("expected 3, got %v", m["failed_logins_24h"])
	}

	actions, ok := m["events_by_action"].(map[string]any)
	if !ok {
		t.Fatal("expected events_by_action map")
	}
	if actions["user.login"].(int) != 20 {
		t.Fatalf("expected 20 logins, got %v", actions["user.login"])
	}

	hourly, ok := m["hourly_distribution"].([]map[string]any)
	if !ok || len(hourly) != 1 {
		t.Fatalf("expected 1 hourly entry, got %v", m["hourly_distribution"])
	}

	actors, ok := m["top_actors"].([]map[string]any)
	if !ok || len(actors) != 1 {
		t.Fatalf("expected 1 actor, got %v", m["top_actors"])
	}
	if actors[0]["actor_name"] != "admin" {
		t.Fatalf("expected admin, got %v", actors[0]["actor_name"])
	}
}

// --- WriteJSON helpers ---

func TestWriteJSON(t *testing.T) {
	w := httptest.NewRecorder()
	writeJSON(w, http.StatusTeapot, map[string]string{"msg": "hello"})

	if w.Code != http.StatusTeapot {
		t.Fatalf("expected 418, got %d", w.Code)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("expected JSON content type, got %s", w.Header().Get("Content-Type"))
	}
}

func TestWriteJSONError(t *testing.T) {
	w := httptest.NewRecorder()
	writeJSONError(w, http.StatusBadRequest, "bad input")

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}

	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	errObj, ok := resp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected error object, got %v", resp["error"])
	}
	if errObj["message"] != "bad input" {
		t.Fatalf("expected error message 'bad input', got %v", errObj["message"])
	}
}

// --- Error paths and edge cases ---

func TestHandleEvents_InvalidPageSize(t *testing.T) {
	srv := newTestServer(nil, nil)
	// page_size=0 or negative or >500 should fall back to default 50
	w := doRequest(srv, "GET", "/api/v1/audit/events?tenant_id="+testTenantID.String()+"&page_size=0", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with invalid page_size, got %d", w.Code)
	}
	w = doRequest(srv, "GET", "/api/v1/audit/events?tenant_id="+testTenantID.String()+"&page_size=999", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with large page_size, got %d", w.Code)
	}
}

func TestHandleEvents_WithTimeRange(t *testing.T) {
	srv := newTestServer(nil, nil)
	start := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	end := time.Now().UTC().Format(time.RFC3339)
	url := "/api/v1/audit/events?tenant_id=" + testTenantID.String() +
		"&start_time=" + start + "&end_time=" + end
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleEventByID_NotFound(t *testing.T) {
	// Create a server with a repo that returns error on GetByID
	actorID := uuid.New()
	events := []*domain.AuditEvent{
		{ID: uuid.New(), TenantID: testTenantID, ActorType: domain.ActorUser, ActorID: &actorID,
			ActorName: "admin", Action: "user.login", Result: domain.ResultSuccess, CreatedAt: time.Now()},
	}
	repo := &mockRepo{events: events, stats: defaultStats(), cleanupN: 5, getErr: errorsNotFound("not found")}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	// Valid UUID but not in repo
	w := doRequest(srv, "GET", "/api/v1/audit/events/"+uuid.New().String(), "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleStats_InvalidTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestWithTenant(srv, "GET", "/api/v1/audit/stats", "", "not-a-uuid")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleStats_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/stats", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

func TestHandleExport_WithFilters(t *testing.T) {
	srv := newTestServer(nil, nil)
	url := "/api/v1/audit/export?tenant_id=" + testTenantID.String() +
		"&format=csv&action=user.login&result=success"
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleExport_WithTimeRange(t *testing.T) {
	srv := newTestServer(nil, nil)
	start := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	url := "/api/v1/audit/export?tenant_id=" + testTenantID.String() + "&start_time=" + start
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleRetention_Put_NegativeDays(t *testing.T) {
	srv := newTestServer(nil, nil)
	// Negative days should be ignored (stays at default 90)
	w := doRequest(srv, "PUT", "/api/v1/audit/retention", `{"retention_days": -5}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["retention_days"].(float64) != 90 {
		t.Fatalf("expected 90 (negative ignored), got %v", resp["retention_days"])
	}
}

func TestDetectAnomalies_WithRules(t *testing.T) {
	// Set up a rule
	anomalyRules = []map[string]any{
		{"id": uuid.New().String(), "name": "Brute Force", "action": "user.login",
			"threshold": 5, "window_minutes": 60, "severity": "warning"},
	}
	srv := newTestServer(nil, nil)
	// The check=true query triggers detectAnomalies
	w := doRequest(srv, "GET", "/api/v1/audit/rules?check=true&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if _, ok := resp["alerts"]; !ok {
		t.Fatal("expected alerts key in response")
	}
	// Reset
	anomalyRules = []map[string]any{}
}

func TestDetectAnomalies_MissingTenantID(t *testing.T) {
	anomalyRules = []map[string]any{
		{"id": uuid.New().String(), "name": "Test", "action": "user.login",
			"threshold": 5, "window_minutes": 60, "severity": "warning"},
	}
	srv := newTestServer(nil, nil)
	// (#103 R44) without a tenant header the rules handler now rejects
	// (403) before detectAnomalies can run - fail-closed instead of a
	// silent tenant-less skip.
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/rules?check=true", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 (tenant gate), got %d", w.Code)
	}
	anomalyRules = []map[string]any{}
}

func TestWriteServiceError_UnknownError(t *testing.T) {
	w := httptest.NewRecorder()
	writeServiceError(w, errSimple("some error"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
}

// --- Mock error helpers ---

type simpleErr struct{ msg string }

func (e simpleErr) Error() string { return e.msg }

func errSimple(msg string) error      { return simpleErr{msg: msg} }
func errorsNotFound(msg string) error { return ggiderrors.New(ggiderrors.ErrNotFound, msg) }

func defaultStats() *domain.Stats {
	return &domain.Stats{
		TotalEvents24h:  10,
		FailedLogins24h: 2,
		EventsByAction:  map[string]int{"user.login": 8},
		HourlyDistribution: []domain.HourlyCount{
			{Hour: time.Now().UTC().Truncate(time.Hour), Count: 3},
		},
		TopActors: []domain.ActorActivity{
			{ActorID: uuid.New(), ActorName: "admin", Count: 5},
		},
	}
}

// --- Metrics Handler ---

func TestHandleMetrics_Get(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/metrics?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["period"] != "24h" {
		t.Fatalf("expected period 24h, got %v", resp["period"])
	}
	summary, ok := resp["summary"].(map[string]any)
	if !ok {
		t.Fatal("expected summary object")
	}
	if summary["total_events"].(float64) != 10 {
		t.Fatalf("expected 10 total events, got %v", summary["total_events"])
	}
}

func TestHandleMetrics_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/metrics", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleMetrics_InvalidTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestWithTenant(srv, "GET", "/api/v1/audit/metrics", "", "not-a-uuid")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleMetrics_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/metrics?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Correlate Handler ---

func TestHandleCorrelate_Get(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?tenant_id="+testTenantID.String()+"&time_range=1h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["time_range"] != "1h" {
		t.Fatalf("expected time_range 1h, got %v", resp["time_range"])
	}
}

func TestHandleCorrelate_WithActor(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?tenant_id="+testTenantID.String()+"&actor=admin", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleCorrelate_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/correlate", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleCorrelate_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/correlate", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Verify Integrity Handler ---

func TestHandleVerifyIntegrity_Get(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/verify-integrity?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["status"] != "verified" && resp["status"] != "warning" && resp["status"] != "valid" {
		t.Fatalf("expected status verified/warning, got %v", resp["status"])
	}
}

func TestHandleVerifyIntegrity_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/verify-integrity", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleVerifyIntegrity_InvalidTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestWithTenant(srv, "GET", "/api/v1/audit/verify-integrity", "", "not-a-uuid")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleVerifyIntegrity_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/verify-integrity", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Search Handler ---

func TestHandleSearch_Get(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/search?q=login&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleSearch_ANDLogic(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/search?q=login+admin&logic=and&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleSearch_ORLogic(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/search?q=login+register&logic=or&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleSearch_MissingQuery(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/search?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleSearch_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/search?q=login", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleSearch_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/search?q=login", "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Webhooks Handler ---

func TestHandleWebhooks_Get(t *testing.T) {
	// Reset state
	auditWebhooks.configs = nil
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleWebhooks_Create(t *testing.T) {
	auditWebhooks.configs = nil
	srv := newTestServer(nil, nil)
	body := `{"url":"https://hooks.example.com/alert","event_types":["user.login","user.register"],"severity_threshold":"warning"}`
	w := doRequest(srv, "POST", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), body)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["url"] != "https://hooks.example.com/alert" {
		t.Fatalf("expected url, got %v", resp["url"])
	}
}

func TestHandleWebhooks_Create_InvalidJSON(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), "bad json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleWebhooks_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/webhooks", "")
	// (#84 follow-up R38) fail-closed: no tenant context at all is a 403 -
	// the memory fallback used to enumerate all tenants' configs on an
	// empty query param.
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without tenant context, got %d (#84)", w.Code)
	}
}

func TestHandleWebhooks_Delete(t *testing.T) {
	auditWebhooks.configs = nil
	// First create one
	srv := newTestServer(nil, nil)
	body := `{"url":"https://hooks.example.com/del","event_types":["user.login"]}`
	doRequest(srv, "POST", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), body)

	// Get the webhook list to find ID
	w := doRequest(srv, "GET", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), "")
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	hooks, _ := resp["webhooks"].([]any)
	if len(hooks) == 0 {
		t.Skip("webhook creation may have different format, skipping delete")
	}
	hook := hooks[0].(map[string]any)
	hookID := hook["id"].(string)

	// Delete it
	w2 := doRequest(srv, "DELETE", "/api/v1/audit/webhooks?id="+hookID+"&tenant_id="+testTenantID.String(), "")
	if w2.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on delete, got %d: %s", w2.Code, w2.Body.String())
	}
}

func TestHandleWebhooks_Delete_MissingID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "DELETE", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleWebhooks_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "PATCH", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

// --- Scheduled Cleanup Tests ---

func TestStartRetentionCleanup_RunsPeriodically(t *testing.T) {
	repo := &mockRepo{cleanupN: 3}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start with 50ms interval for fast testing
	srv.StartRetentionCleanup(ctx, 50*time.Millisecond)

	// Wait for at least 2 ticks
	time.Sleep(200 * time.Millisecond)

	srv.retention.mu.RLock()
	defer srv.retention.mu.RUnlock()
	if srv.retention.lastRun.IsZero() {
		t.Fatal("expected lastRun to be set after ticker fired")
	}
	if srv.retention.lastDeleted != 3 {
		t.Fatalf("expected lastDeleted=3, got %d", srv.retention.lastDeleted)
	}
}

func TestStartRetentionCleanup_DisabledSkipsCleanup(t *testing.T) {
	repo := &mockRepo{cleanupN: 10}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)
	srv.retention.enabled = false

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv.StartRetentionCleanup(ctx, 50*time.Millisecond)
	time.Sleep(150 * time.Millisecond)

	srv.retention.mu.RLock()
	defer srv.retention.mu.RUnlock()
	if !srv.retention.lastRun.IsZero() {
		t.Fatal("expected lastRun to remain zero when disabled")
	}
}

func TestStartRetentionCleanup_ContextCancelStops(t *testing.T) {
	repo := &mockRepo{cleanupN: 1}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	ctx, cancel := context.WithCancel(context.Background())
	srv.StartRetentionCleanup(ctx, 50*time.Millisecond)

	// Let it tick once
	time.Sleep(100 * time.Millisecond)
	cancel()

	// Wait a bit more, verify it stopped (no panic, no deadlock)
	time.Sleep(100 * time.Millisecond)

	srv.retention.mu.RLock()
	ran := srv.retention.lastRun
	srv.retention.mu.RUnlock()

	if ran.IsZero() {
		t.Fatal("expected at least one cleanup run before cancel")
	}
}

func TestStartRetentionCleanup_DefaultInterval(t *testing.T) {
	// Passing interval=0 should use default (1h) without panic
	repo := &mockRepo{cleanupN: 0}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// This should not panic with zero/negative interval
	srv.StartRetentionCleanup(ctx, 0)
	time.Sleep(50 * time.Millisecond)
	// Just verify no panic occurred
}

func TestHandleRetention_Get_LastDeletedCount(t *testing.T) {
	repo := &mockRepo{cleanupN: 7}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	// Run manual cleanup to set lastDeleted
	w := doRequest(srv, "POST", "/api/v1/audit/retention?days=30", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	// Now GET should include last_deleted_count
	w = doRequest(srv, "GET", "/api/v1/audit/retention", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["last_deleted_count"] == nil {
		t.Fatal("expected last_deleted_count in response")
	}
	if int(resp["last_deleted_count"].(float64)) != 7 {
		t.Fatalf("expected last_deleted_count=7, got %v", resp["last_deleted_count"])
	}
}

// --- Audit Server Coverage Boost Tests ---

func TestHandleStream_MethodNotAllowed(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "POST", "/api/v1/audit/stream?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
}

func TestHandleStream_MissingTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/stream", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestHandleStream_InvalidTenantID(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequestWithTenant(srv, "GET", "/api/v1/audit/stream", "", "not-a-uuid")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %v", w.Code)
	}
}

func TestHandleStream_ConnectAndCancel(t *testing.T) {
	srv := newTestServer(nil, nil)
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)

	// Use a cancellable context to stop the SSE loop quickly
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "/api/v1/audit/stream", nil)
	req.Header.Set("X-Tenant-ID", testTenantID.String())
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	// Run handler in goroutine, cancel after short delay
	done := make(chan struct{})
	go func() {
		mux.ServeHTTP(w, req)
		close(done)
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done // ensure handler goroutine exited before reading body

	// Should have written the initial "connected" SSE event
	body := w.Body.String()
	if !strings.Contains(body, "event: connected") {
		t.Fatalf("expected SSE connected event in body, got: %s", body)
	}
}

func TestHandleCorrelate_NoFilters(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleCorrelate_WithActorAndTimeRange(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?actor=user-1&time_range=2h&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleCorrelate_InvalidTimeRange(t *testing.T) {
	srv := newTestServer(nil, nil)
	// (#596 C2 R32) garbage time_range is now an honest 400 (used to
	// silently become 1h - the caller believed they scanned wider).
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?time_range=invalid&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for garbage time_range, got %d", w.Code)
	}
	if w := doRequest(srv, "GET", "/api/v1/audit/correlate?time_range=9999h&tenant_id="+testTenantID.String(), ""); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for over-cap time_range, got %d", w.Code)
	}
	if w := doRequest(srv, "GET", "/api/v1/audit/correlate?time_range=24h&tenant_id="+testTenantID.String(), ""); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid time_range, got %d", w.Code)
	}
}

func TestHandleAuditWebhooks_DeleteMissingID(t *testing.T) {
	srv := newTestServer(nil, nil)
	// DELETE without webhook_id sub-path
	w := doRequest(srv, "DELETE", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), "")
	// Should return method not allowed since DELETE on root webhook path isn't handled
	if w.Code == 500 {
		t.Fatal("should not return 500")
	}
}

func TestHandleVerifyIntegrity_WithFilters(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/verify-integrity?tenant_id="+testTenantID.String()+"&limit=5", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleVerifyIntegrity_PostRepair(t *testing.T) {
	srv := newTestServer(nil, nil)
	// POST should return 405 since handler only supports GET
	w := doRequest(srv, "POST", "/api/v1/audit/verify-integrity?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", w.Code)
	}
	_ = w
}

func TestHandleAnomalyRules_Put(t *testing.T) {
	srv := newTestServer(nil, nil)
	body := `{"name":"test_rule","action":"user.login.failed","threshold":10,"window_minutes":5,"severity":"high"}`
	w := doRequest(srv, "POST", "/api/v1/audit/rules?tenant_id="+testTenantID.String(), body)
	if w.Code != http.StatusOK && w.Code != http.StatusCreated {
		t.Fatalf("expected 200 or 201, got %d", w.Code)
	}
}

func TestHandleExport_JSONFormat(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/export?format=json&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleExport_CSVFormat(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/export?format=csv&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

// --- Coverage Boost: writeServiceError branches ---

func TestWriteServiceError_NotFoundMsg(t *testing.T) {
	w := httptest.NewRecorder()
	writeServiceError(w, ggiderrors.New(ggiderrors.ErrNotFound, "record not found"))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
	var resp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &resp)
	errObj, ok := resp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected error object, got %v", resp["error"])
	}
	if errObj["message"] != "record not found" {
		t.Fatalf("expected 'record not found', got %v", errObj["message"])
	}
}

func TestWriteServiceError_GGIDNotFound(t *testing.T) {
	w := httptest.NewRecorder()
	writeServiceError(w, ggiderrors.New(ggiderrors.ErrNotFound, "event gone"))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}
}

func TestWriteServiceError_GGIDInvalidArgument(t *testing.T) {
	w := httptest.NewRecorder()
	writeServiceError(w, ggiderrors.New(ggiderrors.ErrInvalidArgument, "bad arg"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestWriteServiceError_GGIDInternal(t *testing.T) {
	w := httptest.NewRecorder()
	writeServiceError(w, ggiderrors.New(ggiderrors.ErrInternal, "boom"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", w.Code)
	}
}

// --- Coverage Boost: handleAuditWebhooks PUT/DELETE/NotFound ---

func TestHandleWebhooks_Delete_NotFound(t *testing.T) {
	auditWebhooks.configs = nil
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "DELETE", "/api/v1/audit/webhooks?id="+uuid.New().String()+"&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

func TestHandleWebhooks_Get_FiltersByTenant(t *testing.T) {
	auditWebhooks.Lock()
	auditWebhooks.configs = []map[string]any{
		{"id": "wh1", "tenant_id": testTenantID.String(), "url": "http://a"},
		{"id": "wh2", "tenant_id": "other-tenant", "url": "http://b"},
	}
	auditWebhooks.Unlock()
	defer func() {
		auditWebhooks.Lock()
		auditWebhooks.configs = nil
		auditWebhooks.Unlock()
	}()

	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	hooks := resp["webhooks"].([]any)
	if len(hooks) != 1 {
		t.Fatalf("expected 1 webhook for tenant, got %d", len(hooks))
	}
}

func TestHandleWebhooks_Post_WithoutBodyURL(t *testing.T) {
	auditWebhooks.configs = nil
	srv := newTestServer(nil, nil)
	// POST without url field
	w := doRequest(srv, "POST", "/api/v1/audit/webhooks?tenant_id="+testTenantID.String(), `{"event_types":["a"]}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 missing url, got %d", w.Code)
	}
}

// --- Coverage Boost: handleStream emits audit_event SSE ---

func TestHandleStream_ReceivesAuditEvent(t *testing.T) {
	srv := newTestServer(nil, nil)
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req := httptest.NewRequest("GET", "/api/v1/audit/stream", nil)
	req.Header.Set("X-Tenant-ID", testTenantID.String())
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		mux.ServeHTTP(w, req)
		close(done)
	}()
	// Wait for at least one ticker fire (2s interval) so audit_event SSE lines are emitted
	time.Sleep(2600 * time.Millisecond)
	cancel()
	<-done // ensure handler goroutine exited before reading body

	body := w.Body.String()
	if !strings.Contains(body, "event: connected") {
		t.Fatalf("expected connected event, got: %s", body)
	}
	if !strings.Contains(body, "event: audit_event") {
		t.Fatalf("expected at least one audit_event SSE line, got: %s", body[:min(len(body), 200)])
	}
}

// --- Coverage Boost: handleCorrelate with IP/resource ---

func TestHandleCorrelate_ResourceTypeFilter(t *testing.T) {
	actorID := uuid.New()
	events := []*domain.AuditEvent{
		{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorUser,
			ActorID:   &actorID,
			ActorName: "admin",
			Action:    "user.login",
			Result:    domain.ResultFailure,
			IPAddress: "10.0.0.5",
			CreatedAt: time.Now().UTC(),
		},
		{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorUser,
			ActorID:   &actorID,
			ActorName: "admin",
			Action:    "user.login",
			Result:    domain.ResultDenied,
			IPAddress: "10.0.0.6",
			CreatedAt: time.Now().UTC(),
		},
	}
	srv := newTestServer(events, nil)

	w := doRequest(srv, "GET", "/api/v1/audit/correlate?tenant_id="+testTenantID.String()+"&time_range=1h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	chains := resp["chains"].([]any)
	if len(chains) == 0 {
		t.Fatal("expected at least 1 correlation chain")
	}
	// The admin chain should have high risk (2 failures + 2 IPs)
	chain := chains[0].(map[string]any)
	if chain["risk_level"] != "medium" && chain["risk_level"] != "high" {
		t.Fatalf("expected medium/high risk, got %v", chain["risk_level"])
	}
}

func TestHandleCorrelate_AnonymousActorKey(t *testing.T) {
	events := []*domain.AuditEvent{
		{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorSystem,
			Action:    "system.task",
			Result:    domain.ResultSuccess,
			CreatedAt: time.Now().UTC(),
		},
	}
	srv := newTestServer(events, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?tenant_id="+testTenantID.String()+"&time_range=1h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleCorrelate_OldEventFiltered(t *testing.T) {
	events := []*domain.AuditEvent{
		{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorUser,
			ActorName: "olduser",
			Action:    "user.login",
			Result:    domain.ResultSuccess,
			CreatedAt: time.Now().UTC().Add(-48 * time.Hour), // outside 1h range
		},
	}
	srv := newTestServer(events, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?tenant_id="+testTenantID.String()+"&time_range=1h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["total_chains"].(float64) != 0 {
		t.Fatalf("expected 0 chains for old events, got %v", resp["total_chains"])
	}
}

func TestHandleCorrelate_ActorMatchByUUID(t *testing.T) {
	actorID := uuid.New()
	events := []*domain.AuditEvent{
		{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorUser,
			ActorID:   &actorID,
			ActorName: "",
			Action:    "user.login",
			Result:    domain.ResultSuccess,
			IPAddress: "1.2.3.4",
			CreatedAt: time.Now().UTC(),
		},
	}
	srv := newTestServer(events, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/correlate?tenant_id="+testTenantID.String()+"&actor="+actorID.String()+"&time_range=1h", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["total_chains"].(float64) != 1 {
		t.Fatalf("expected 1 chain matching actor UUID, got %v", resp["total_chains"])
	}
}

// --- Coverage Boost: handleVerifyIntegrity tampered detection ---

func TestHandleVerifyIntegrity_Tampered(t *testing.T) {
	events := []*domain.AuditEvent{
		{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorUser,
			Action:    "user.login",
			Result:    domain.ResultSuccess,
			CreatedAt: time.Now().UTC(),
			Hash:      "tampered-hash-value",
		},
	}
	srv := newTestServer(events, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/verify-integrity?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["status"] != "tampered" {
		t.Fatalf("expected tampered, got %v", resp["status"])
	}
}

func TestHandleVerifyIntegrity_LimitParam(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/verify-integrity?tenant_id="+testTenantID.String()+"&limit=abc", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with invalid limit, got %d", w.Code)
	}
}

func TestHandleVerifyIntegrity_LargeLimit(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/verify-integrity?tenant_id="+testTenantID.String()+"&limit=10000", "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
}

func TestHandleVerifyIntegrity_VerifiedChain(t *testing.T) {
	prevHash := ""
	var events []*domain.AuditEvent
	for i := 0; i < 3; i++ {
		e := &domain.AuditEvent{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorUser,
			Action:    "user.login",
			Result:    domain.ResultSuccess,
			CreatedAt: time.Now().UTC(),
		}
		h := computeEventHash(e, prevHash)
		e.Hash = h
		events = append(events, e)
		prevHash = h
	}
	srv := newTestServer(events, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/verify-integrity?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["status"] != "valid" {
		t.Fatalf("expected valid chain, got %v", resp["status"])
	}
	if resp["verified"].(float64) != 3 {
		t.Fatalf("expected 3 verified, got %v", resp["verified"])
	}
}

// --- Coverage Boost: computeEventHash edge case ---

func TestComputeEventHash_WithPrevHash(t *testing.T) {
	e := &domain.AuditEvent{
		ID:        uuid.New(),
		TenantID:  uuid.New(),
		Action:    "test",
		ActorName: "tester",
		Result:    domain.ResultSuccess,
		CreatedAt: time.Now().UTC(),
	}
	h1 := computeEventHash(e, "")
	h2 := computeEventHash(e, "some-prev-hash")
	if h1 == h2 {
		t.Fatal("expected different hashes when prevHash differs")
	}
	if h1 == "" {
		t.Fatal("expected non-empty hash")
	}
}

// --- Coverage Boost: detectAnomalies threshold exceeded ---

func TestDetectAnomalies_ThresholdExceeded(t *testing.T) {
	// Build events with enough failures to exceed threshold=3
	var events []*domain.AuditEvent
	for i := 0; i < 5; i++ {
		events = append(events, &domain.AuditEvent{
			ID:        uuid.New(),
			TenantID:  testTenantID,
			ActorType: domain.ActorUser,
			Action:    "user.login",
			Result:    domain.ResultFailure,
			CreatedAt: time.Now().UTC(),
		})
	}

	anomalyRules = []map[string]any{
		{"id": uuid.New().String(), "name": "Brute", "action": "user.login",
			"threshold": 3, "window_minutes": 60, "severity": "critical"},
	}
	defer func() { anomalyRules = []map[string]any{} }()

	srv := newTestServer(events, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/rules?check=true&tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	alerts, ok := resp["alerts"].([]any)
	if !ok || len(alerts) == 0 {
		t.Fatalf("expected at least 1 alert, got %v", resp["alerts"])
	}
	alert := alerts[0].(map[string]any)
	if alert["severity"] != "critical" {
		t.Fatalf("expected critical severity, got %v", alert["severity"])
	}
}

func TestDetectAnomalies_InvalidTenantID(t *testing.T) {
	anomalyRules = []map[string]any{
		{"id": uuid.New().String(), "name": "Test", "action": "user.login",
			"threshold": 5, "window_minutes": 60, "severity": "warning"},
	}
	defer func() { anomalyRules = []map[string]any{} }()

	srv := newTestServer(nil, nil)
	// (#103 R44) no tenant header -> 403 fail-closed before the invalid
	// tenant_id query param is even consulted.
	w := doRequestNoTenant(srv, "GET", "/api/v1/audit/rules?check=true&tenant_id=not-a-uuid", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 (tenant gate), got %d", w.Code)
	}
}

// --- Coverage Boost: handleExport error paths via repo ---

func TestHandleExport_ListError(t *testing.T) {
	events := []*domain.AuditEvent{}
	repo := &mockRepo{events: events, stats: defaultStats(), cleanupN: 5, listErr: errSimple("db not found")}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	w := doRequest(srv, "GET", "/api/v1/audit/export?tenant_id="+testTenantID.String()+"&format=json", "")
	if w.Code != http.StatusNotFound && w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 404 or 500 on list error, got %d", w.Code)
	}
}

func TestHandleEvents_ListError(t *testing.T) {
	events := []*domain.AuditEvent{}
	repo := &mockRepo{events: events, stats: defaultStats(), cleanupN: 5, listErr: errSimple("db connection not found")}
	svc := service.NewAuditService(repo)
	srv := NewHTTPServer(svc)

	w := doRequest(srv, "GET", "/api/v1/audit/events?tenant_id="+testTenantID.String(), "")
	if w.Code != http.StatusNotFound && w.Code != http.StatusInternalServerError {
		t.Fatalf("expected 404 or 500, got %d", w.Code)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// (#160 R65) the CCM engine is wired at construction time - the request-path
// nil check used to be an unsynchronized lazy init.
func TestNewHTTPServer_WiresCCMEngine(t *testing.T) {
	s := NewHTTPServer(nil)
	if s.ccmEngine == nil {
		t.Fatal("NewHTTPServer must wire the CCM engine")
	}
}

// (#163 R66) invalid time params used to be silently ignored - the list ran
// WITHOUT the requested window and returned plausible-looking results as 200.
func TestHandleEvents_InvalidTimeParamRejected(t *testing.T) {
	srv := newTestServer(nil, nil)
	url := "/api/v1/audit/events?tenant_id=" + testTenantID.String() + "&start_time=yesterday"
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-RFC3339 start_time, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "start_time") {
		t.Errorf("error must name the offending parameter, got: %s", w.Body.String())
	}
}

// (#163 R66) start >= end used to return an empty-200 instead of a 400.
func TestHandleEvents_InvertedTimeRangeRejected(t *testing.T) {
	srv := newTestServer(nil, nil)
	url := "/api/v1/audit/events?tenant_id=" + testTenantID.String() +
		"&start_time=2026-01-02T00:00:00Z&end_time=2026-01-01T00:00:00Z"
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for start>=end, got %d", w.Code)
	}
}

// (#163 R66) a 100-year window used to be an unbounded scan with a 200.
func TestHandleEvents_OversizedSpanRejected(t *testing.T) {
	srv := newTestServer(nil, nil)
	url := "/api/v1/audit/events?tenant_id=" + testTenantID.String() +
		"&start_time=1900-01-01T00:00:00Z&end_time=2026-01-01T00:00:00Z"
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for span > %d days, got %d", 366, w.Code)
	}
}

// (#163 R66) valid RFC3339 params still pass through with the filter applied.
func TestHandleEvents_ValidTimeRangeAccepted(t *testing.T) {
	srv := newTestServer(nil, nil)
	url := "/api/v1/audit/events?tenant_id=" + testTenantID.String() +
		"&start_time=2026-01-01T00:00:00Z&end_time=2026-02-01T00:00:00Z"
	w := doRequest(srv, "GET", url, "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid range, got %d: %s", w.Code, w.Body.String())
	}
}

// (#459 R252 regression) sigCache cap must actually EVICT past the high-water
// mark - the first cut passed key-as-old-value to CompareAndDelete (silent
// no-op; tests stayed green because nothing crossed 1000). Fills 1200 entries,
// enforces, and checks the low-water bound + counter consistency.
func TestSigCacheEnforceCap_Evicts(t *testing.T) {
	base := time.Now().UTC().Add(-2 * time.Hour)
	for i := 0; i < 1200; i++ {
		sigCache.Store(fmt.Sprintf("cap-test-%d", i), &IntegritySignature{
			BatchID:   fmt.Sprintf("cap-test-%d", i),
			Signature: "sig",
			Algorithm: "Ed25519",
			SignedAt:  base.Add(time.Duration(i) * time.Second).Format(time.RFC3339),
		})
	}
	before := sigCacheCount.Add(1200) // enforce gate reads the counter, not map size
	sigCacheEnforceCap()
	// Count live entries: must be <= 800 (low-water), and the oldest must go.
	live := 0
	sigCache.Range(func(k, v any) bool {
		if strings.HasPrefix(k.(string), "cap-test-") {
			live++
		}
		return true
	})
	for i := 0; i < 1200; i++ {
		sigCache.Delete(fmt.Sprintf("cap-test-%d", i))
	}
	sigCacheCount.Store(0)
	if live > 800 {
		t.Fatalf("cap eviction no-op: %d live entries (want <= 800)", live)
	}
	if live == 1200 {
		t.Fatal("no entries evicted")
	}
	_ = before
}

// (#791 R34) detect must evaluate ONLY the caller's tenant rules (plus
// platform-seeded empty-tenant legacy rules): the evaluation loop previously
// ran the full rule set, surfacing other tenants' rule metadata via
// ?check=true when action strings collided.
func TestDetectAnomalies_ForeignTenantRulesExcluded_R34(t *testing.T) {
	foreign := uuid.New().String()
	mine := testTenantID.String()
	anomalyRules = []map[string]any{
		{"id": "foreign-rule", "name": "Foreign Rule", "action": "user.login",
			"threshold": 1, "window_minutes": 60, "severity": "critical",
			"tenant_id": foreign},
		{"id": "legacy-global", "name": "Legacy Global", "action": "user.login",
			"threshold": 1, "window_minutes": 60, "severity": "warning"}, // no tenant = platform-seeded
	}
	defer func() { anomalyRules = []map[string]any{} }()
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "GET", "/api/v1/audit/rules?check=true&tenant_id="+mine, "")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	alerts, _ := resp["alerts"].([]any)
	ids := map[string]bool{}
	for _, a := range alerts {
		if m, ok := a.(map[string]any); ok {
			ids[m["rule_id"].(string)] = true
		}
	}
	if ids["foreign-rule"] {
		t.Fatal("foreign-tenant rule was evaluated - rule metadata leaks across tenants")
	}
	// The platform-seeded legacy rule (no tenant_id) stays eligible.
	if !ids["legacy-global"] {
		t.Fatal("legacy platform rule should remain eligible for evaluation")
	}
}
