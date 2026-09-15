package server

import (
	"encoding/json"
	"net/http"
)

type AttributeMapping struct {
	SourceAttribute string            `json:"source_attribute"`
	TargetField     string            `json:"target_field"`
	TransformRule   string            `json:"transform_rule"`
	PerIdpOverride  map[string]string `json:"per_idp_override"`
}

type AttributeMappingResult struct {
	Mappings   []AttributeMapping `json:"mappings"`
	TestResult struct {
		Input  string `json:"input"`
		Output string `json:"output"`
		Valid  bool   `json:"valid"`
	} `json:"test_mapping"`
}

func (h *HTTPHandler) handleSAMLAttributeMapping(w http.ResponseWriter, r *http.Request) {
	// (#716 R75 sa-43 residue) whole-handler platform:admin gate (#713 canon).
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := AttributeMappingResult{}
		result.Mappings = []AttributeMapping{
			{SourceAttribute: "email", TargetField: "user.email", TransformRule: "direct", PerIdpOverride: map[string]string{"azure-ad": "userPrincipalName"}},
			{SourceAttribute: "firstName", TargetField: "user.first_name", TransformRule: "direct"},
			{SourceAttribute: "lastName", TargetField: "user.last_name", TransformRule: "direct"},
			{SourceAttribute: "groups", TargetField: "user.groups", TransformRule: "regex:CN=([^,]+)", PerIdpOverride: map[string]string{"okta": "regex:app_([^,]+)"}},
			{SourceAttribute: "department", TargetField: "user.department", TransformRule: "constant:engineering"},
		}
		result.TestResult.Input = "CN=admins,OU=groups,DC=example"
		result.TestResult.Output = "admins"
		result.TestResult.Valid = true
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req struct {
			Mappings []AttributeMapping `json:"mappings"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#716 R75) PUT field bounds.
		if len(req.Mappings) > 256 {
			writeJSONError(w, http.StatusBadRequest, "too many mappings (max 256)")
			return
		}
		for _, m := range req.Mappings {
			if len(m.SourceAttribute) > 255 || len(m.TargetField) > 255 || len(m.TransformRule) > 255 {
				writeJSONError(w, http.StatusBadRequest, "mapping field too long (max 255)")
				return
			}
			if len(m.PerIdpOverride) > 64 {
				writeJSONError(w, http.StatusBadRequest, "too many per_idp_override entries (max 64)")
				return
			}
			for k, v := range m.PerIdpOverride {
				if len(k) > 128 || len(v) > 128 {
					writeJSONError(w, http.StatusBadRequest, "per_idp_override entry too long (max 128)")
					return
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "count": len(req.Mappings)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
