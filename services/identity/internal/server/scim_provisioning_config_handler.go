package server

import (
	"encoding/json"
	"net/http"
)

type ProvisioningConfig struct {
	Endpoint             string            `json:"endpoint"`
	MappingRules         map[string]string `json:"mapping_rules"`
	Triggers             []string          `json:"triggers"`
	SyncDirection        string            `json:"sync_direction"`
	DeprovisionOnDisable bool              `json:"deprovision_on_disable"`
	TestConnection       struct {
		Status    string `json:"status"`
		LatencyMs int    `json:"latency_ms"`
		UsersSync int    `json:"users_synced"`
	} `json:"test_connection"`
}

func (h *HTTPHandler) handleSCIMProvisioningConfig(w http.ResponseWriter, r *http.Request) {
	// (#716 R75 sa-43 residue) same canon as the #713 R74 config gates:
	// platform-global echo config - whole-handler platform:admin gate.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := ProvisioningConfig{
			Endpoint:             "https://scim.example.com/v2",
			MappingRules:         map[string]string{"userName": "username", "emails": "email", "displayName": "full_name", "active": "status"},
			Triggers:             []string{"user_create", "user_update", "user_disable", "group_change"},
			SyncDirection:        "bidirectional",
			DeprovisionOnDisable: true,
		}
		result.TestConnection.Status = "ok"
		result.TestConnection.LatencyMs = 85
		result.TestConnection.UsersSync = 450
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req ProvisioningConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#716 R75) PUT field bounds.
		if len(req.Endpoint) > 512 {
			writeJSONError(w, http.StatusBadRequest, "endpoint too long (max 512)")
			return
		}
		if req.SyncDirection != "" && req.SyncDirection != "inbound" && req.SyncDirection != "outbound" && req.SyncDirection != "bidirectional" {
			writeJSONError(w, http.StatusBadRequest, "sync_direction must be inbound, outbound or bidirectional")
			return
		}
		if len(req.MappingRules) > 64 {
			writeJSONError(w, http.StatusBadRequest, "too many mapping_rules (max 64)")
			return
		}
		for k, v := range req.MappingRules {
			if len(k) > 128 || len(v) > 128 {
				writeJSONError(w, http.StatusBadRequest, "mapping_rules entry too long (max 128)")
				return
			}
		}
		if len(req.Triggers) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many triggers (max 32)")
			return
		}
		for _, t := range req.Triggers {
			if len(t) > 64 {
				writeJSONError(w, http.StatusBadRequest, "trigger entry too long (max 64)")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated"})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
