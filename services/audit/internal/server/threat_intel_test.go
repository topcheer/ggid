package httpserver

import (
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/google/uuid"
)

func TestThreatIntelSources_NilRepo(t *testing.T) {
	s := &HTTPServer{threatIntelRepo: nil}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/threat-intel/sources", nil)
	rec := httptest.NewRecorder()
	s.handleThreatIntel(rec, req)

	if rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 200 or 503, got %d", rec.Code)
	}
}

func TestThreatIntelCheck_NoMatch(t *testing.T) {
	repo := repository.NewThreatIntelRepository(nil)
	s := &HTTPServer{threatIntelRepo: repo}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/threat-intel/check",
		strings.NewReader(`{"indicator":"1.2.3.4","indicator_type":"ip"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleThreatIntel(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"matched":false`) {
		t.Fatalf("expected matched:false, got %s", body)
	}
}

func TestThreatIntelCheck_BadJSON(t *testing.T) {
	repo := repository.NewThreatIntelRepository(nil)
	s := &HTTPServer{threatIntelRepo: repo}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/threat-intel/check",
		strings.NewReader(`{invalid`))
	rec := httptest.NewRecorder()
	s.handleThreatIntel(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad JSON, got %d", rec.Code)
	}
}

func TestThreatIntelSources_List(t *testing.T) {
	repo := repository.NewThreatIntelRepository(nil)
	s := &HTTPServer{threatIntelRepo: repo}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/threat-intel/sources", nil)
	rec := httptest.NewRecorder()
	s.handleThreatIntel(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for list, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"sources"`) {
		t.Fatalf("expected sources in response, got %s", body)
	}
}

func TestThreatIntelStats(t *testing.T) {
	repo := repository.NewThreatIntelRepository(nil)
	s := &HTTPServer{threatIntelRepo: repo}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/threat-intel/stats", nil)
	rec := httptest.NewRecorder()
	s.handleThreatIntel(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"sources_enabled"`) {
		t.Fatalf("expected stats fields, got %s", body)
	}
}

func TestGetAdapter(t *testing.T) {
	ipAdapter := getAdapter("ip")
	if _, ok := ipAdapter.(*AbuseIPDBAdapter); !ok {
		t.Fatalf("expected *AbuseIPDBAdapter for 'ip', got %T", ipAdapter)
	}

	domainAdapter := getAdapter("domain")
	if _, ok := domainAdapter.(*OTXAdapter); !ok {
		t.Fatalf("expected *OTXAdapter for 'domain', got %T", domainAdapter)
	}
}

// (#767 R499) the stored api_endpoint is polled server-side by the
// collector - unvalidated URLs were a persistent SSRF surface. Pins the
// intake guard (reuses the package's R256-hardened validateWebhookURL).
func TestThreatIntelSources_SSRFIntake(t *testing.T) {
	s := &HTTPServer{}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/threat-intel/sources", strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", "11111111-1111-1111-1111-111111111111")
		w := httptest.NewRecorder()
		s.handleThreatIntelSources(w, req, uuid.MustParse("11111111-1111-1111-1111-111111111111"))
		return w
	}
	if w := post(`{"name":"m","source_type":"otx","api_endpoint":"http://169.254.169.254/latest/meta-data"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("metadata endpoint must 400, got %d", w.Code)
	}
	if w := post(`{"name":"m","source_type":"otx","api_endpoint":"http://127.0.0.1:8080/x"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("loopback endpoint must 400, got %d", w.Code)
	}
	if w := post(`{"name":"m","source_type":"otx","api_endpoint":"file:///etc/passwd"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("non-http scheme must 400, got %d", w.Code)
	}
}

// (#sa-49 R44) A repo error must render 503 - the historical
// err != nil || match == nil arm answered matched:false with 200 while the
// database was down (fail-open on a blacklist verdict).
func TestThreatCheckResult_DBErrorIs503(t *testing.T) {
	rec := httptest.NewRecorder()
	writeThreatCheckResult(rec, nil, stderrors.New("db down"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("DB error must be 503, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"matched"`) {
		t.Fatalf("DB error must not fabricate a matched verdict: %s", rec.Body.String())
	}
}

// Clean no-match stays 200 matched:false (nil pool / ErrNoRows path).
func TestThreatCheckResult_CleanNoMatchIs200False(t *testing.T) {
	rec := httptest.NewRecorder()
	writeThreatCheckResult(rec, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("clean no-match must be 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"matched":false`) {
		t.Fatalf("clean no-match must be matched:false, got %s", rec.Body.String())
	}
}

// (#sa-49 R44) source_type must be whitelisted at creation: a typo'd value
// used to be stored and the collector silently fell back to the OTX domain
// adapter, contradicting the declared source type.
func TestThreatIntelCreate_BadSourceTypeRejected(t *testing.T) {
	repo := repository.NewThreatIntelRepository(nil)
	s := &HTTPServer{threatIntelRepo: repo}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/threat-intel/sources",
		strings.NewReader(`{"name":"s","source_type":"ips","api_endpoint":"https://feed.example.com/x"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleThreatIntel(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("source_type=ips must be 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "ip, domain, url") {
		t.Fatalf("error must enumerate valid source types, got: %s", rec.Body.String())
	}
}
