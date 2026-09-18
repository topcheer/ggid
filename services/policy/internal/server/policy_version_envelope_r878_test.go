package httpserver

// (#878 R72) pin: the policy-domain list envelope must be the wrapped canon
// ({"versions":[...],"count":n}, mirroring policy_exceptions_handler) - a
// bare array cannot gain pagination metadata without a breaking change.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPolicyVersionList_WrappedEnvelope_R878(t *testing.T) {
	s := &HTTPServer{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/policies/versions", nil)
	w := httptest.NewRecorder()
	s.handlePolicyVersionList(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}

	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("response must be a JSON object, got %v body=%s (bare array = pre-#878 shape)", err, w.Body.String())
	}
	if _, ok := body["versions"]; !ok {
		t.Fatalf("missing versions key: %s", w.Body.String())
	}
	if cnt, ok := body["count"].(float64); !ok || cnt < 0 {
		t.Fatalf("missing/invalid count: %s", w.Body.String())
	}
}
