package httpserver

// (R55 #NEW) the SBOM endpoints used to serve a fabricated 5-component BOM
// with stale versions (jwt 5.2.1 vs actual 5.3.1, go-redis 9.7.0 vs actual
// 9.21.0; ~150 real modules), an invalid CycloneDX 1.5 serialNumber and a
// per-request refreshed timestamp. Honest 501 now (#838 precedent).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func assertNoFabricatedBOM(t *testing.T, path string, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("GET %s: fabricated BOM must 501, got %d: %s", path, w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "CycloneDX") ||
		strings.Contains(w.Body.String(), "go-redis") ||
		strings.Contains(w.Body.String(), "serialNumber") {
		t.Fatalf("GET %s: no fabricated BOM content may remain: %s", path, w.Body.String())
	}
}

func TestSBOM_Honest501_R55(t *testing.T) {
	s := &HTTPServer{}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit/sbom", nil)
	w := httptest.NewRecorder()
	s.handleSBOM(w, req)
	assertNoFabricatedBOM(t, "/api/v1/audit/sbom", w)

	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/sbom/github.com/golang-jwt/jwt", nil)
	w = httptest.NewRecorder()
	s.handleSBOMComponent(w, req)
	assertNoFabricatedBOM(t, "/api/v1/audit/sbom/{name}", w)
}

func TestSBOM_MethodGuardKept_R55(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/audit/sbom", nil)
	w := httptest.NewRecorder()
	s.handleSBOM(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("method guard must keep 405, got %d", w.Code)
	}
}
