package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
)

type SoDConflictDetectionConfig struct {
	Rules struct {
		ByRole       []string `json:"by_role"`
		ByPermission []string `json:"by_permission"`
		ByResource   []string `json:"by_resource"`
	} `json:"rules"`
	SensitivityLevels map[string]string `json:"sensitivity_levels"`
	AutoRemediate     string            `json:"auto_remediate"`
	ExceptionWorkflow bool              `json:"exception_workflow"`
}

func (s *HTTPServer) handleSoDConflictDetectionConfig(w http.ResponseWriter, r *http.Request) {
	// (#716 R75 sa-43 residue) platform-global echo config - whole-handler
	// platform:admin gate, #713 R74 canon; scope parsing mirrors the local
	// feature-flags gate (#308): space-separated gateway-joined tokens.
	hasAdmin := false
	for _, sc := range strings.Fields(r.Header.Get("X-Scopes")) {
		if sc == "platform:admin" {
			hasAdmin = true
			break
		}
	}
	if !hasAdmin {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := SoDConflictDetectionConfig{}
		result.Rules.ByRole = []string{"admin+auditor", "developer+deployer", "approver+executor"}
		result.Rules.ByPermission = []string{"write+delete:same_resource", "grant+revoke:same_scope"}
		result.Rules.ByResource = []string{"prod_db+prod_deploy", "user_create+user_delete"}
		result.SensitivityLevels = map[string]string{"critical": "require_ciso_approval", "high": "require_manager_approval", "medium": "log_only"}
		result.AutoRemediate = "request_approval"
		result.ExceptionWorkflow = true
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req SoDConflictDetectionConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#716 R75) PUT field bounds.
		for _, list := range [][]string{req.Rules.ByRole, req.Rules.ByPermission, req.Rules.ByResource} {
			if len(list) > 64 {
				writeJSONError(w, http.StatusBadRequest, "too many rules entries (max 64)")
				return
			}
			for _, e := range list {
				if len(e) > 255 {
					writeJSONError(w, http.StatusBadRequest, "rules entry too long (max 255)")
					return
				}
			}
		}
		if len(req.SensitivityLevels) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many sensitivity_levels (max 32)")
			return
		}
		for k, v := range req.SensitivityLevels {
			if len(k) > 128 || len(v) > 128 {
				writeJSONError(w, http.StatusBadRequest, "sensitivity_levels entry too long (max 128)")
				return
			}
		}
		if len(req.AutoRemediate) > 64 {
			writeJSONError(w, http.StatusBadRequest, "auto_remediate too long (max 64)")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated"})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
