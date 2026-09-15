package server

// (#716 R75 sa-43 residue) regression pins: the three identity echo-only
// config faces (SCIM provisioning / SAML attribute mapping / SCIM group
// mapping) must sit behind the whole-handler platform:admin gate (#713
// R74 canon) and cap PUT field sizes before echoing "updated".

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func r716Call(t *testing.T, h func(http.ResponseWriter, *http.Request), method, scopes, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/", strings.NewReader(body))
	if scopes != "" {
		req.Header.Set("X-Scopes", scopes)
	}
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

func TestSCIMProvisioningConfig_GateAndBounds_R716(t *testing.T) {
	s := &HTTPHandler{}

	if rr := r716Call(t, s.handleSCIMProvisioningConfig, http.MethodGet, "", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("GET without scope: want 403, got %d", rr.Code)
	}
	if rr := r716Call(t, s.handleSCIMProvisioningConfig, http.MethodPut, "", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("PUT without scope: want 403, got %d", rr.Code)
	}
	if rr := r716Call(t, s.handleSCIMProvisioningConfig, http.MethodGet, "platform:admin", ""); rr.Code != http.StatusOK {
		t.Fatalf("GET with scope: want 200, got %d", rr.Code)
	}
	if rr := r716Call(t, s.handleSCIMProvisioningConfig, http.MethodPut, "platform:admin", `{"endpoint":"https://x","sync_direction":"inbound"}`); rr.Code != http.StatusOK {
		t.Fatalf("valid PUT: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	if rr := r716Call(t, s.handleSCIMProvisioningConfig, http.MethodPut, "platform:admin", `{"sync_direction":"sideways"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("bad sync_direction: want 400, got %d", rr.Code)
	}
	big := `{"mapping_rules":{"` + strings.Repeat("k", 129) + `":"v"}}`
	if rr := r716Call(t, s.handleSCIMProvisioningConfig, http.MethodPut, "platform:admin", big); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized mapping_rules key: want 400, got %d", rr.Code)
	}
}

func TestSAMLAttributeMapping_GateAndBounds_R716(t *testing.T) {
	s := &HTTPHandler{}

	if rr := r716Call(t, s.handleSAMLAttributeMapping, http.MethodGet, "", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("GET without scope: want 403, got %d", rr.Code)
	}
	if rr := r716Call(t, s.handleSAMLAttributeMapping, http.MethodPut, "tenant:admin", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("PUT with tenant scope only: want 403, got %d", rr.Code)
	}
	if rr := r716Call(t, s.handleSAMLAttributeMapping, http.MethodPut, "platform:admin", `{"mappings":[{"source_attribute":"email","target_field":"user.email"}]}`); rr.Code != http.StatusOK {
		t.Fatalf("valid PUT: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	big := `{"mappings":[{"source_attribute":"` + strings.Repeat("a", 256) + `","target_field":"x"}]}`
	if rr := r716Call(t, s.handleSAMLAttributeMapping, http.MethodPut, "platform:admin", big); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized source_attribute: want 400, got %d", rr.Code)
	}
}

func TestSCIMGroupMapping_GateAndBounds_R716(t *testing.T) {
	s := &HTTPHandler{}

	if rr := r716Call(t, s.handleSCIMGroupMapping, http.MethodGet, "", ""); rr.Code != http.StatusForbidden {
		t.Fatalf("GET without scope: want 403, got %d", rr.Code)
	}
	if rr := r716Call(t, s.handleSCIMGroupMapping, http.MethodPut, "platform:admin", `{"mappings":[{"external_group":"CN=a","local_role":"viewer"}]}`); rr.Code != http.StatusOK {
		t.Fatalf("valid PUT: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	big := `{"mappings":[{"external_group":"` + strings.Repeat("g", 256) + `","local_role":"v"}]}`
	if rr := r716Call(t, s.handleSCIMGroupMapping, http.MethodPut, "platform:admin", big); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized external_group: want 400, got %d", rr.Code)
	}
}
