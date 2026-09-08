package server

import (
	"bytes"
	"encoding/json"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// (#431 R223) feature-config strings are capped before hitting TEXT columns.
func TestZTNA_FieldCaps_400(t *testing.T) {
	h := &HTTPHandler{}

	oversized := strings.Repeat("x", 5000) // > 2048 upstream_url cap, > 128 name cap
	for _, tc := range []struct {
		name string
		body string
	}{
		{"oversized name", `{"name":"` + oversized + `","slug":"s","upstream_url":"http://u"}`},
		{"oversized upstream_url", `{"name":"n","slug":"s","upstream_url":"http://` + oversized + `"}`},
		{"oversized description", `{"name":"n","slug":"s","upstream_url":"http://u","description":"` + oversized + `"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ztna/apps", bytes.NewBufferString(tc.body))
		req.Header.Set("X-Scopes", "tenant:admin")
		w := httptest.NewRecorder()
		h.ztnaCreateApp(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d want 400 (#431)", tc.name, w.Code)
		}
	}
}

// (#438 R227) enum-ish columns reject unknown values.
func TestZTNA_AuthModeWhitelist_400(t *testing.T) {
	h := &HTTPHandler{}
	for _, am := range []string{"garbage-mode-" + strings.Repeat("x", 4000), "basic"} {
		body, _ := json.Marshal(map[string]any{"name": "n", "slug": "s", "upstream_url": "https://u", "auth_mode": am})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ztna/apps", bytes.NewBuffer(body))
		req.Header.Set("X-Scopes", "tenant:admin")
		w := httptest.NewRecorder()
		h.ztnaCreateApp(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("auth_mode %q: got %d want 400 (#438)", am[:12], w.Code)
		}
	}
}

func TestFederation_EntityEnums_400(t *testing.T) {
	h := &HTTPHandler{}
	for _, tc := range []struct {
		field string
		val   string
	}{
		{"entity_type", "mega-idp"},
		{"protocol", "cas"},
		{"trust_level", "ultra"},
		{"trust_direction", "sideways"},
	} {
		body, _ := json.Marshal(map[string]any{"entity_id": "e", "entity_name": "n", tc.field: tc.val})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/federation/entities", bytes.NewBuffer(body))
		req.Header.Set("X-Scopes", "tenant:admin")
		tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
		req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
		w := httptest.NewRecorder()
		h.fedEntities(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s=%s: got %d want 400 (#438)", tc.field, tc.val, w.Code)
		}
	}
}

func TestFederation_TransformEnums_400(t *testing.T) {
	h := &HTTPHandler{}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"bad source_protocol", `{"name":"n","source_protocol":"cas","target_protocol":"oidc"}`},
		{"oversized transform_type", `{"name":"n","source_protocol":"saml","target_protocol":"oidc","transform_type":"` + strings.Repeat("x", 200) + `"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/federation/transform-rules", bytes.NewBufferString(tc.body))
		req.Header.Set("X-Scopes", "tenant:admin")
		tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
		req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
		w := httptest.NewRecorder()
		h.fedTransformRules(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d want 400 (#438)", tc.name, w.Code)
		}
	}
}

func TestHRConnector_NameCap_400(t *testing.T) {
	h := &HTTPHandler{}
	body, _ := json.Marshal(map[string]any{
		"name": strings.Repeat("x", 500),
		"type": "workday",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hr/connectors", bytes.NewBuffer(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	w := httptest.NewRecorder()
	h.handleHRConnectors(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("oversized hr name: got %d want 400 (#431)", w.Code)
	}
}

func TestFederation_FieldCaps_400(t *testing.T) {
	h := &HTTPHandler{}
	big := strings.Repeat("x", 5000)
	// entity arm via handleFederationEntities needs admin scope + tenant ctx;
	// call the decode+cap path directly through the handler mux shape instead.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"oversized entity_name", `{"entity_id":"e","entity_name":"` + big + `"}`},
		{"oversized metadata_url", `{"entity_id":"e","entity_name":"n","metadata_url":"` + big + `"}`},
		{"oversized jwks_url", `{"entity_id":"e","entity_name":"n","jwks_url":"` + big + `"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/federation/entities", bytes.NewBufferString(tc.body))
		req.Header.Set("X-Scopes", "tenant:admin")
		tid := uuid.MustParse("11111111-1111-1111-1111-111111111111")
		req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{TenantID: tid}))
		w := httptest.NewRecorder()
		h.fedEntities(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d want 400 (#432)", tc.name, w.Code)
		}
	}
}
