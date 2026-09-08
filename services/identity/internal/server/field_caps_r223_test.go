package server

import (
	"bytes"
	"encoding/json"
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
