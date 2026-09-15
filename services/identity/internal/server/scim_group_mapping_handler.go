package server

import (
	"encoding/json"
	"net/http"
)

type GroupMappingEntry struct {
	ExternalGroup  string            `json:"external_group"`
	LocalRole      string            `json:"local_role"`
	AutoProvision  bool              `json:"auto_provision"`
	PerAppOverride map[string]string `json:"per_app_override"`
	SyncDirection  string            `json:"sync_direction"`
	LastSyncStatus string            `json:"last_sync_status"`
}

type GroupMappingResult struct {
	Mappings      []GroupMappingEntry `json:"mappings"`
	TotalMappings int                 `json:"total_mappings"`
	LastSyncAt    string              `json:"last_sync_at"`
}

func (h *HTTPHandler) handleSCIMGroupMapping(w http.ResponseWriter, r *http.Request) {
	// (#716 R75 sa-43 residue) whole-handler platform:admin gate (#713 canon).
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := GroupMappingResult{
			Mappings: []GroupMappingEntry{
				{ExternalGroup: "CN=admins,OU=groups", LocalRole: "admin", AutoProvision: true, PerAppOverride: map[string]string{"slack": "admin", "github": "owner"}, SyncDirection: "inbound", LastSyncStatus: "success"},
				{ExternalGroup: "CN=developers,OU=groups", LocalRole: "developer", AutoProvision: true, PerAppOverride: map[string]string{"slack": "member", "github": "write"}, SyncDirection: "bidirectional", LastSyncStatus: "success"},
				{ExternalGroup: "CN=viewers,OU=groups", LocalRole: "viewer", AutoProvision: false, PerAppOverride: map[string]string{}, SyncDirection: "inbound", LastSyncStatus: "pending"},
			},
			TotalMappings: 3,
			LastSyncAt:    "2025-01-15T08:00:00Z",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req struct {
			Mappings []GroupMappingEntry `json:"mappings"`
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
			if len(m.ExternalGroup) > 255 || len(m.LocalRole) > 255 {
				writeJSONError(w, http.StatusBadRequest, "mapping field too long (max 255)")
				return
			}
			if len(m.PerAppOverride) > 64 {
				writeJSONError(w, http.StatusBadRequest, "too many per_app_override entries (max 64)")
				return
			}
			for k, v := range m.PerAppOverride {
				if len(k) > 128 || len(v) > 128 {
					writeJSONError(w, http.StatusBadRequest, "per_app_override entry too long (max 128)")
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
