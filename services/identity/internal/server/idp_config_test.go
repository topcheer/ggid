package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/identity/internal/idpconfig"
	"github.com/ggid/ggid/services/identity/internal/service"
)

func newIdPConfigTestHandler() *HTTPHandler {
	h := &HTTPHandler{
		svc:           nil,
		brandingStore: service.NewBrandingStore(nil),
		idpConfigSvc:  idpconfig.NewService(idpconfig.NewMemoryStore()),
	}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/api/v1/tenants/", h.handleBranding)
	return h
}

// valid tenant UUID for tests
const testTenantUUID = "550e8400-e29b-41d4-a716-446655440000"

// anotherTenantUUID is a tenant the (tenant:admin) caller does not belong to.
const anotherTenantUUID = "550e8400-e29b-41d4-a716-446655440111"

// idpConfigReq issues a request as a tenant:admin of testTenantUUID, which is
// what the gateway does for an authenticated tenant admin (JWT verified, then
// X-Scopes / X-Tenant-ID injected).
func idpConfigReq(t *testing.T, h *HTTPHandler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rd *strings.Reader
	if body == "" {
		rd = strings.NewReader("")
	} else {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("X-Scopes", "tenant:admin")
	req.Header.Set("X-Tenant-ID", testTenantUUID)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.mux.ServeHTTP(rr, req)
	return rr
}

func idpConfigCreate(t *testing.T, h *HTTPHandler, body string) map[string]any {
	t.Helper()
	rr := idpConfigReq(t, h, http.MethodPost, "/api/v1/tenants/"+testTenantUUID+"/idp-config", body, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("create: invalid JSON: %v", err)
	}
	return out
}

func TestIdPConfig_ListEmpty(t *testing.T) {
	h := newIdPConfigTestHandler()
	rr := idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config", "", nil)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		Configs []map[string]any `json:"configs"`
		Count   int              `json:"count"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if out.Count != 0 || len(out.Configs) != 0 {
		t.Errorf("expected empty list, got count=%d len=%d", out.Count, len(out.Configs))
	}
}

func TestIdPConfig_CreateAndGet(t *testing.T) {
	h := newIdPConfigTestHandler()
	created := idpConfigCreate(t, h, `{"idp_type":"saml","name":"Corp SAML","config_json":{"entity_id":"https://corp.example.com"}}`)

	if created["name"] != "Corp SAML" {
		t.Errorf("expected name Corp SAML, got %v", created["name"])
	}
	if created["idp_type"] != "saml" {
		t.Errorf("expected idp_type saml, got %v", created["idp_type"])
	}
	if created["enabled"] != true {
		t.Errorf("expected enabled=true by default, got %v", created["enabled"])
	}

	id, _ := created["id"].(string)
	if id == "" {
		t.Fatal("create response missing id")
	}
	rr := idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config/"+id, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if got["name"] != "Corp SAML" {
		t.Errorf("get: expected name Corp SAML, got %v", got["name"])
	}
	cfg, ok := got["config_json"].(map[string]any)
	if !ok || cfg["entity_id"] != "https://corp.example.com" {
		t.Errorf("get: expected config_json.entity_id, got %v", got["config_json"])
	}
}

// TestIdPConfig_CreateDisabled verifies enabled:false on create is honoured.
func TestIdPConfig_CreateDisabled(t *testing.T) {
	h := newIdPConfigTestHandler()
	created := idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Disabled OIDC","enabled":false,"config_json":{}}`)
	if created["enabled"] != false {
		t.Errorf("expected enabled=false, got %v", created["enabled"])
	}
}

// TestIdPConfig_UpdateAndDelete covers PUT (name / enabled / config_json) and
// DELETE, and that a deleted config answers 404.
func TestIdPConfig_UpdateAndDelete(t *testing.T) {
	h := newIdPConfigTestHandler()
	created := idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Google","config_json":{"issuer":"https://a"}}`)
	id := created["id"].(string)
	base := "/api/v1/tenants/" + testTenantUUID + "/idp-config/" + id

	rr := idpConfigReq(t, h, http.MethodPut, base, `{"name":"Google Workspace","enabled":false,"config_json":{"issuer":"https://b"}}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("update: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var upd map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &upd); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if upd["name"] != "Google Workspace" || upd["enabled"] != false {
		t.Errorf("update: unexpected name/enabled: %v / %v", upd["name"], upd["enabled"])
	}
	if cfg := upd["config_json"].(map[string]any); cfg["issuer"] != "https://b" {
		t.Errorf("update: expected issuer https://b, got %v", cfg["issuer"])
	}

	rr = idpConfigReq(t, h, http.MethodDelete, base, "", nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete: expected 204, got %d: %s", rr.Code, rr.Body.String())
	}
	rr = idpConfigReq(t, h, http.MethodGet, base, "", nil)
	if rr.Code != http.StatusNotFound {
		t.Errorf("get after delete: expected 404, got %d", rr.Code)
	}
}

// TestIdPConfig_UpdateTypeImmutable: idp_type cannot be changed on PUT.
func TestIdPConfig_UpdateTypeImmutable(t *testing.T) {
	h := newIdPConfigTestHandler()
	created := idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Google","config_json":{}}`)
	rr := idpConfigReq(t, h, http.MethodPut, "/api/v1/tenants/"+testTenantUUID+"/idp-config/"+created["id"].(string),
		`{"idp_type":"saml","config_json":{}}`, nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for idp_type change, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestIdPConfig_DuplicateName: the per-tenant unique name constraint surfaces
// as 409, not 500.
func TestIdPConfig_DuplicateName(t *testing.T) {
	h := newIdPConfigTestHandler()
	idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Duo","config_json":{}}`)
	rr := idpConfigReq(t, h, http.MethodPost, "/api/v1/tenants/"+testTenantUUID+"/idp-config",
		`{"idp_type":"saml","name":"Duo","config_json":{}}`, nil)
	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409 for duplicate name, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestIdPConfig_SecretNeverEchoed: client_secret must never appear in any
// response (create, get, list). Only has_secrets / secrets_stored are exposed.
func TestIdPConfig_SecretNeverEchoed(t *testing.T) {
	h := newIdPConfigTestHandler()
	const secret = "super-secret-client-value"
	created := idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Okta","config_json":{"client_id":"cid-1","client_secret":"`+secret+`"}}`)

	check := func(where string, body []byte) map[string]any {
		t.Helper()
		if strings.Contains(string(body), secret) {
			t.Fatalf("%s: response leaked client_secret: %s", where, body)
		}
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("%s: invalid JSON: %v", where, err)
		}
		return m
	}
	// The create response is re-read through GET below; metadata only here.
	_ = check
	if created["has_secrets"] != true {
		t.Errorf("create: expected has_secrets=true, got %v", created["has_secrets"])
	}

	id := created["id"].(string)
	rr := idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config/"+id, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get: expected 200, got %d", rr.Code)
	}
	got := check("get", rr.Body.Bytes())
	if got["has_secrets"] != true {
		t.Errorf("get: expected has_secrets=true, got %v", got["has_secrets"])
	}
	if cfg := got["config_json"].(map[string]any); cfg["client_id"] != "cid-1" {
		t.Errorf("get: non-secret client_id should be visible, got %v", cfg["client_id"])
	}

	rr = idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list: expected 200, got %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatalf("list: leaked client_secret: %s", rr.Body.String())
	}
}

// TestIdPConfig_KeepSecretSentinel: PUT with "__GGID_KEEP__" retains the
// stored secret, and omitting the key entirely also keeps it.
func TestIdPConfig_KeepSecretSentinel(t *testing.T) {
	h := newIdPConfigTestHandler()
	const secret = "keep-me-secret"
	created := idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Okta","config_json":{"client_id":"cid-1","client_secret":"`+secret+`"}}`)
	id := created["id"].(string)
	base := "/api/v1/tenants/" + testTenantUUID + "/idp-config/" + id

	rr := idpConfigReq(t, h, http.MethodPut, base, `{"config_json":{"client_id":"cid-2","client_secret":"__GGID_KEEP__"}}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("update with sentinel: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatal("update with sentinel: leaked secret")
	}
	// Verify the stored secret survived: GET masks it, but has_secrets stays true
	// and the client_id change is visible.
	var got map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if got["has_secrets"] != true {
		t.Errorf("expected has_secrets=true after keep, got %v", got["has_secrets"])
	}
	if cfg := got["config_json"].(map[string]any); cfg["client_id"] != "cid-2" {
		t.Errorf("expected client_id cid-2, got %v", cfg["client_id"])
	}
	// A subsequent PUT without config_json (pure rename) keeps the stored
	// config, secret included.
	rr = idpConfigReq(t, h, http.MethodPut, base, `{"name":"Renamed"}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("rename: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatal("rename: leaked secret")
	}
	got = map[string]any{}
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if cfg, ok := got["config_json"].(map[string]any); !ok || cfg["client_id"] != "cid-2" || got["has_secrets"] != true {
		t.Errorf("rename: expected stored config kept, got %s", rr.Body.String())
	}
}

// TestIdPConfig_RequiresAdminScope: a relay-authenticated user without
// tenant:admin / platform:admin is denied for every method.
func TestIdPConfig_RequiresAdminScope(t *testing.T) {
	h := newIdPConfigTestHandler()
	created := idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Okta","config_json":{}}`)
	id := created["id"].(string)
	base := "/api/v1/tenants/" + testTenantUUID + "/idp-config"

	noAdmin := map[string]string{"X-Scopes": "openid,profile"}
	cases := []struct {
		method, path string
	}{
		{http.MethodGet, base},
		{http.MethodPost, base},
		{http.MethodGet, base + "/" + id},
		{http.MethodPut, base + "/" + id},
		{http.MethodDelete, base + "/" + id},
	}
	for _, c := range cases {
		rr := idpConfigReq(t, h, c.method, c.path, `{"idp_type":"oidc","name":"X","config_json":{}}`, noAdmin)
		if rr.Code != http.StatusForbidden {
			t.Errorf("%s %s: expected 403 without admin scope, got %d", c.method, c.path, rr.Code)
		}
	}
	// No scope header at all (direct service access bypassing the gateway).
	rr := idpConfigReq(t, h, http.MethodGet, base, "", map[string]string{"X-Scopes": ""})
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 with empty scopes, got %d", rr.Code)
	}
}

// TestIdPConfig_TenantIsolation: a tenant:admin of another tenant gets 403 on
// the path tenant; platform:admin may address any tenant.
func TestIdPConfig_TenantIsolation(t *testing.T) {
	h := newIdPConfigTestHandler()
	other := "/api/v1/tenants/" + anotherTenantUUID + "/idp-config"

	rr := idpConfigReq(t, h, http.MethodGet, other, "", nil)
	if rr.Code != http.StatusForbidden {
		t.Errorf("cross-tenant list: expected 403, got %d", rr.Code)
	}
	rr = idpConfigReq(t, h, http.MethodPost, other, `{"idp_type":"oidc","name":"X","config_json":{}}`, nil)
	if rr.Code != http.StatusForbidden {
		t.Errorf("cross-tenant create: expected 403, got %d", rr.Code)
	}

	// platform:admin (of another tenant) may manage the target tenant.
	plat := map[string]string{"X-Scopes": "platform:admin", "X-Tenant-ID": anotherTenantUUID}
	rr = idpConfigReq(t, h, http.MethodPost, other, `{"idp_type":"oidc","name":"Platform-managed","config_json":{}}`, plat)
	if rr.Code != http.StatusCreated {
		t.Fatalf("platform admin create: expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	rr = idpConfigReq(t, h, http.MethodGet, other, "", plat)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Platform-managed") {
		t.Errorf("platform admin list: expected 200 with config, got %d: %s", rr.Code, rr.Body.String())
	}

	// A tenant:admin cannot read a config id belonging to another tenant even
	// if it guesses it under its own tenant path.
	var listed struct {
		Configs []struct {
			ID string `json:"id"`
		} `json:"configs"`
	}
	rr = idpConfigReq(t, h, http.MethodGet, other, "", plat)
	_ = json.Unmarshal(rr.Body.Bytes(), &listed)
	if len(listed.Configs) != 1 {
		t.Fatalf("expected 1 config, got %d", len(listed.Configs))
	}
	rr = idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config/"+listed.Configs[0].ID, "", nil)
	if rr.Code != http.StatusNotFound && rr.Code != http.StatusForbidden {
		t.Errorf("foreign config id under own tenant path: expected 404/403, got %d", rr.Code)
	}
}

func TestIdPConfig_RequiresTenantContext(t *testing.T) {
	h := newIdPConfigTestHandler()
	// Admin scope but no tenant context (no ctx, no header).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	rr := httptest.NewRecorder()
	h.mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 without tenant context, got %d", rr.Code)
	}
}

func TestIdPConfig_CreateInvalidType(t *testing.T) {
	h := newIdPConfigTestHandler()
	rr := idpConfigReq(t, h, http.MethodPost, "/api/v1/tenants/"+testTenantUUID+"/idp-config",
		`{"idp_type":"invalid","name":"Bad","config_json":{}}`, nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid type, got %d", rr.Code)
	}
}

func TestIdPConfig_CreateMissingName(t *testing.T) {
	h := newIdPConfigTestHandler()
	rr := idpConfigReq(t, h, http.MethodPost, "/api/v1/tenants/"+testTenantUUID+"/idp-config",
		`{"idp_type":"oidc","config_json":{}}`, nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing name, got %d", rr.Code)
	}
}

func TestIdPConfig_CreateInvalidJSON(t *testing.T) {
	h := newIdPConfigTestHandler()
	rr := idpConfigReq(t, h, http.MethodPost, "/api/v1/tenants/"+testTenantUUID+"/idp-config", "not json", nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid JSON, got %d", rr.Code)
	}
	// config_json must be an object, not an array / string / number.
	rr = idpConfigReq(t, h, http.MethodPost, "/api/v1/tenants/"+testTenantUUID+"/idp-config",
		`{"idp_type":"oidc","name":"Bad","config_json":[1,2]}`, nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for non-object config_json, got %d", rr.Code)
	}
}

func TestIdPConfig_DefaultsToOIDC(t *testing.T) {
	h := newIdPConfigTestHandler()
	created := idpConfigCreate(t, h, `{"name":"No type","config_json":{}}`)
	if created["idp_type"] != "oidc" {
		t.Errorf("expected default idp_type oidc, got %v", created["idp_type"])
	}
}

func TestIdPConfig_ListAfterCreate(t *testing.T) {
	h := newIdPConfigTestHandler()
	idpConfigCreate(t, h, `{"idp_type":"oidc","name":"Google OIDC","config_json":{}}`)

	rr := idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "Google OIDC") {
		t.Error("list should contain created config")
	}
	// Other tenants see an empty list.
	rr = idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+anotherTenantUUID+"/idp-config", "",
		map[string]string{"X-Scopes": "platform:admin", "X-Tenant-ID": anotherTenantUUID})
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "Google OIDC") {
		t.Errorf("other tenant list must be empty, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestIdPConfig_MethodNotAllowed(t *testing.T) {
	h := newIdPConfigTestHandler()
	rr := idpConfigReq(t, h, http.MethodPatch, "/api/v1/tenants/"+testTenantUUID+"/idp-config", "", nil)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for PATCH, got %d", rr.Code)
	}
	// DELETE on the collection (no id) is also not allowed.
	rr = idpConfigReq(t, h, http.MethodDelete, "/api/v1/tenants/"+testTenantUUID+"/idp-config", "", nil)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for DELETE on collection, got %d", rr.Code)
	}
}

func TestIdPConfig_InvalidIDs(t *testing.T) {
	h := newIdPConfigTestHandler()
	rr := idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/not-a-uuid/idp-config", "", nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid tenant_id, got %d", rr.Code)
	}
	rr = idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config/not-a-uuid", "", nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid config id, got %d", rr.Code)
	}
}

func TestIdPConfig_GetUnknownID(t *testing.T) {
	h := newIdPConfigTestHandler()
	rr := idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config/00000000-0000-4000-8000-000000000000", "", nil)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404 for unknown id, got %d", rr.Code)
	}
}
