package httpserver

// (#716 R75) regression pin: the SoD conflict-detection config face must
// sit behind the whole-handler platform:admin gate (#713 canon; local scope
// parsing mirrors the feature-flags gate) and cap PUT field sizes.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSoDConflictConfig_GateAndBounds_R716(t *testing.T) {
	s := &HTTPServer{}

	put := func(scopes, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/policy/sod/conflict-detection-config", strings.NewReader(body))
		if scopes != "" {
			req.Header.Set("X-Scopes", scopes)
		}
		rr := httptest.NewRecorder()
		s.handleSoDConflictDetectionConfig(rr, req)
		return rr
	}

	if rr := put("", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("PUT without scope: want 403, got %d", rr.Code)
	}
	if rr := put("tenant:admin", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("PUT tenant scope only: want 403, got %d", rr.Code)
	}
	if rr := put("platform:admin", `{"auto_remediate":"request_approval"}`); rr.Code != http.StatusOK {
		t.Fatalf("valid PUT: want 200, got %d body=%s", rr.Code, rr.Body.String())
	}
	big := `{"rules":{"by_role":["` + strings.Repeat("r", 256) + `"]}}`
	if rr := put("platform:admin", big); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized rules entry: want 400, got %d", rr.Code)
	}
	if rr := put("platform:admin", `{"sensitivity_levels":{"critical":"`+strings.Repeat("x", 129)+`"}}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized sensitivity value: want 400, got %d", rr.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/policy/sod/conflict-detection-config", nil)
	rr := httptest.NewRecorder()
	s.handleSoDConflictDetectionConfig(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("GET without scope: want 403, got %d", rr.Code)
	}
}
