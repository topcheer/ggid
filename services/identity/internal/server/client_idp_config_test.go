package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ggid/ggid/services/identity/internal/idpconfig"
	"github.com/ggid/ggid/services/identity/internal/service"
)

// The management API of the connectors an app owns: the tenant's rules
// (admin scope, the caller's tenant, secrets never answered) and the app's
// (the path's client, one entry per provider).

func newClientIdPConfigTestHandler() *HTTPHandler {
	h := &HTTPHandler{
		brandingStore:      service.NewBrandingStore(nil),
		idpConfigSvc:       idpconfig.NewService(idpconfig.NewMemoryStore()),
		clientIdpConfigSvc: idpconfig.NewClientService(idpconfig.NewClientMemoryStore()),
	}
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/api/v1/tenants/", h.handleBranding)
	return h
}

const testClientPath = "/api/v1/tenants/" + testTenantUUID + "/clients/gcid_app/idp-config"

func clientIdPCreate(t *testing.T, h *HTTPHandler, body string) map[string]any {
	t.Helper()
	rr := idpConfigReq(t, h, http.MethodPost, testClientPath, body, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("create: invalid JSON: %v", err)
	}
	return out
}

func TestClientIdPConfig_CreateAndGet(t *testing.T) {
	h := newClientIdPConfigTestHandler()
	created := clientIdPCreate(t, h, `{"idp_type":"oidc","name":"Apple","config_json":{"client_id":"com.example.web","team_id":"TEAM","key_id":"KEY1","private_key":"-----BEGIN PRIVATE KEY-----\nMATERIAL\n-----END PRIVATE KEY-----","native_apps":{"gcid_app":"com.example.app"},"account_linking_prompt":true}}`)

	if created["client_id"] != "gcid_app" || created["tenant_id"] != testTenantUUID {
		t.Errorf("the answer must name the app and the tenant: %v / %v", created["client_id"], created["tenant_id"])
	}
	if created["name"] != "apple" || created["idp_type"] != "oidc" || created["enabled"] != true {
		t.Errorf("unexpected entry: %v", created)
	}
	if created["has_secrets"] != true {
		t.Errorf("a stored secret must be reported as configured: %v", created)
	}
	body := jsonString(created)
	if strings.Contains(body, "MATERIAL") {
		t.Errorf("the private key must never be answered: %s", body)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(jsonString(created["config_json"])), &cfg); err != nil {
		t.Fatalf("config_json is not an object: %v", err)
	}
	if cfg["team_id"] != "TEAM" || cfg["account_linking_prompt"] != true {
		t.Errorf("non-secret fields must be kept: %v", cfg)
	}
	if _, present := cfg["private_key"]; present {
		t.Errorf("the private key must not be in config_json: %v", cfg)
	}
	if apps, ok := cfg["native_apps"].(map[string]any); !ok || apps["gcid_app"] != "com.example.app" {
		t.Errorf("native_apps must be kept: %v", cfg["native_apps"])
	}

	id, _ := created["id"].(string)
	rr := idpConfigReq(t, h, http.MethodGet, testClientPath+"/"+id, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if got["client_id"] != "gcid_app" || got["name"] != "apple" {
		t.Errorf("get: unexpected entry: %v", got)
	}

	// The list of the app holds it; another app's list does not; and the
	// tenant's own list is not touched by it.
	rr = idpConfigReq(t, h, http.MethodGet, testClientPath, "", nil)
	var list struct {
		Configs []map[string]any `json:"configs"`
		Count   int              `json:"count"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || rr.Code != http.StatusOK || list.Count != 1 {
		t.Fatalf("list of the app: %d %s", rr.Code, rr.Body.String())
	}
	if list.Configs[0]["client_id"] != "gcid_app" {
		t.Errorf("list: %v", list.Configs[0])
	}
	rr = idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/clients/gcid_other/idp-config", "", nil)
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || rr.Code != http.StatusOK || list.Count != 0 {
		t.Fatalf("list of another app: %d %s", rr.Code, rr.Body.String())
	}
	rr = idpConfigReq(t, h, http.MethodGet, "/api/v1/tenants/"+testTenantUUID+"/idp-config", "", nil)
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || rr.Code != http.StatusOK || list.Count != 0 {
		t.Fatalf("the tenant's list must not hold the app's entry: %d %s", rr.Code, rr.Body.String())
	}
}

func TestClientIdPConfig_UpdateKeepsSecretsAndSwitches(t *testing.T) {
	h := newClientIdPConfigTestHandler()
	created := clientIdPCreate(t, h, `{"name":"google","config_json":{"client_id":"cid-1","client_secret":"s3cr3t!"}}`)
	id, _ := created["id"].(string)
	path := testClientPath + "/" + id

	// Without config_json: the stored config stays, only the switch moves.
	rr := idpConfigReq(t, h, http.MethodPut, path, `{"enabled":false}`, nil)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), `"enabled":true`) {
		t.Fatalf("switch off: %d %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "s3cr3t!") {
		t.Fatalf("the secret leaked on update: %s", rr.Body.String())
	}
	// A new client id with the stored secret kept (the keep sentinel).
	rr = idpConfigReq(t, h, http.MethodPut, path, `{"name":"google","enabled":true,"config_json":{"client_id":"cid-2","client_secret":"__GGID_KEEP__"}}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("update with the keep sentinel: %d %s", rr.Code, rr.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if got["enabled"] != true || got["has_secrets"] != true {
		t.Fatalf("the stored secret must survive the keep sentinel: %s", rr.Body.String())
	}
	cfg := map[string]any{}
	if err := json.Unmarshal([]byte(jsonString(got["config_json"])), &cfg); err != nil || cfg["client_id"] != "cid-2" {
		t.Fatalf("the new client id must be stored: %v %v", cfg, err)
	}
	if names, _ := got["secrets_stored"].([]any); len(names) != 1 || names[0] != "client_secret" {
		t.Fatalf("secrets_stored: %v", got["secrets_stored"])
	}

	// The protocol cannot change.
	rr = idpConfigReq(t, h, http.MethodPut, path, `{"idp_type":"saml"}`, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("changing idp_type: want 400, got %d", rr.Code)
	}

	// Delete, then the entry is gone.
	rr = idpConfigReq(t, h, http.MethodDelete, path, "", nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete: want 204, got %d: %s", rr.Code, rr.Body.String())
	}
	rr = idpConfigReq(t, h, http.MethodGet, path, "", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("get after delete: want 404, got %d", rr.Code)
	}
}

func TestClientIdPConfig_CreatedSwitchedOff(t *testing.T) {
	h := newClientIdPConfigTestHandler()
	// "Turn this provider off for this app" is one request.
	created := clientIdPCreate(t, h, `{"name":"github","enabled":false,"config_json":{}}`)
	if created["enabled"] != false || created["has_secrets"] != false {
		t.Fatalf("unexpected entry: %v", created)
	}
}

func TestClientIdPConfig_Authorization(t *testing.T) {
	h := newClientIdPConfigTestHandler()
	created := clientIdPCreate(t, h, `{"name":"google","config_json":{"client_id":"cid-1","client_secret":"s3cr3t!"}}`)
	id, _ := created["id"].(string)
	for name, tc := range map[string]struct {
		method, path string
		hdr          map[string]string
		want         int
	}{
		"no admin scope":           {http.MethodGet, testClientPath, map[string]string{"X-Scopes": "tenant:user"}, http.StatusForbidden},
		"another tenant":           {http.MethodGet, testClientPath, map[string]string{"X-Tenant-ID": anotherTenantUUID}, http.StatusForbidden},
		"another tenant, changing": {http.MethodDelete, testClientPath + "/" + id, map[string]string{"X-Tenant-ID": anotherTenantUUID}, http.StatusForbidden},
		"platform admin":           {http.MethodGet, testClientPath, map[string]string{"X-Tenant-ID": anotherTenantUUID, "X-Scopes": "platform:admin"}, http.StatusOK},
		"no tenant at all":         {http.MethodGet, testClientPath, map[string]string{"X-Tenant-ID": ""}, http.StatusForbidden},
		"patch":                    {http.MethodPatch, testClientPath, nil, http.StatusMethodNotAllowed},
		"deeper path":              {http.MethodGet, testClientPath + "/" + id + "/extra", nil, http.StatusBadRequest},
		"bad config id":            {http.MethodGet, testClientPath + "/not-a-uuid", nil, http.StatusBadRequest},
		"bad tenant id":            {http.MethodGet, "/api/v1/tenants/not-a-uuid/clients/gcid_app/idp-config", nil, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			rr := idpConfigReq(t, h, tc.method, tc.path, "", tc.hdr)
			if rr.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, rr.Code, rr.Body.String())
			}
			if tc.want != http.StatusOK && strings.Contains(rr.Body.String(), "s3cr3t!") {
				t.Fatalf("a refused request must not answer a secret: %s", rr.Body.String())
			}
		})
	}
	// The entry still exists: nothing refused had an effect.
	if rr := idpConfigReq(t, h, http.MethodGet, testClientPath+"/"+id, "", nil); rr.Code != http.StatusOK {
		t.Fatalf("the entry must be untouched, got %d", rr.Code)
	}
}

func TestClientIdPConfig_RefusesWhatItCannotServe(t *testing.T) {
	h := newClientIdPConfigTestHandler()
	clientIdPCreate(t, h, `{"name":"google","config_json":{"client_id":"cid-1"}}`)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"a second entry for the provider": {`{"name":"Google","config_json":{}}`, http.StatusConflict},
		"saml":                            {`{"idp_type":"saml","name":"corp","config_json":{}}`, http.StatusBadRequest},
		"no name":                         {`{"config_json":{}}`, http.StatusBadRequest},
		"a name that is not a slug":       {`{"name":"My Provider","config_json":{}}`, http.StatusBadRequest},
		"config_json not an object":       {`{"name":"github","config_json":[]}`, http.StatusBadRequest},
		"not JSON":                        {`{`, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			rr := idpConfigReq(t, h, http.MethodPost, testClientPath, tc.body, nil)
			if rr.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, rr.Code, rr.Body.String())
			}
		})
	}
}

func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
