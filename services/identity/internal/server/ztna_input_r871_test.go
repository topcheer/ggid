package server

// (#871 R69) pins: the ZTNA app-create ingress must reject unparseable
// upstream URLs (the gateway consumer silently drops such routes) and
// oversized JSONB blobs; the logs filter must 400 on a bad app_id instead
// of silently degrading to full-tenant logs.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

func ztnaReqCtx(r *http.Request) *http.Request {
	return r.WithContext(ggidtenant.WithContext(context.Background(),
		&ggidtenant.Context{TenantID: uuid.New()}))
}

func TestZTNAAppCreate_UpstreamURLScheme_R871(t *testing.T) {
	h := &HTTPHandler{}
	bad := []string{
		"not-a-url",
		"ftp://example.com/app",
		"http://", // no host
		"example.com/app",
	}
	for _, u := range bad {
		body := `{"name":"n","slug":"s","upstream_url":"` + u + `"}`
		req := ztnaReqCtx(httptest.NewRequest(http.MethodPost, "/api/v1/ztna/apps", strings.NewReader(body)))
		w := httptest.NewRecorder()
		h.ztnaCreateApp(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("upstream_url %q must 400, got %d", u, w.Code)
		}
	}
	// Valid http(s) URL passes the URL leg (later legs decide the rest).
	req := ztnaReqCtx(httptest.NewRequest(http.MethodPost, "/api/v1/ztna/apps",
		strings.NewReader(`{"name":"n","slug":"s","upstream_url":"http://example.com/app"}`)))
	w := httptest.NewRecorder()
	h.ztnaCreateApp(w, req)
	if w.Code == http.StatusBadRequest && strings.Contains(w.Body.String(), "upstream_url") {
		t.Fatalf("valid http URL must pass the URL leg")
	}
}

func TestZTNAAppCreate_JSONBBlobCap_R871(t *testing.T) {
	h := &HTTPHandler{}
	// access_policy over 64KB marshaled - must be rejected at ingress.
	huge := strings.Repeat("a", 70_000)
	body := `{"name":"n","slug":"s","upstream_url":"http://e.com/a","access_policy":{"k":"` + huge + `"}}`
	req := ztnaReqCtx(httptest.NewRequest(http.MethodPost, "/api/v1/ztna/apps", strings.NewReader(body)))
	w := httptest.NewRecorder()
	h.ztnaCreateApp(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("oversized access_policy must 400, got %d", w.Code)
	}
}

func TestZTNALogs_BadAppIDIs400_R871(t *testing.T) {
	h := &HTTPHandler{}
	req := ztnaReqCtx(httptest.NewRequest(http.MethodGet, "/api/v1/ztna/logs?app_id=not-a-uuid", nil))
	w := httptest.NewRecorder()
	h.ztnaListLogs(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad app_id must 400 (was silent full-tenant degrade), got %d", w.Code)
	}
}

func TestZTNAPut_UpstreamAndBlobChecks_R871(t *testing.T) {
	h := &HTTPHandler{}
	// (sa-267) the PUT arm initially bypassed the POST checks.
	body := `{"name":"n","upstream_url":"ftp://example.com/x"}`
	req := ztnaReqCtx(httptest.NewRequest(http.MethodPut, "/api/v1/ztna/apps/"+uuid.New().String(), strings.NewReader(body)))
	w := httptest.NewRecorder()
	h.ztnaAppByID(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT with bad scheme must 400, got %d", w.Code)
	}

	huge := strings.Repeat("a", 70_000)
	body = `{"name":"n","upstream_url":"http://e.com/a","inject_headers":{"k":"` + huge + `"}}`
	req = ztnaReqCtx(httptest.NewRequest(http.MethodPut, "/api/v1/ztna/apps/"+uuid.New().String(), strings.NewReader(body)))
	w = httptest.NewRecorder()
	h.ztnaAppByID(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT with oversized inject_headers must 400, got %d", w.Code)
	}
}
