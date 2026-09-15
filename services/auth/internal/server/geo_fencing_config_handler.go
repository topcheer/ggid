package server

import (
	"encoding/json"
	"net/http"
)

type GeoFencingConfig struct {
	Enabled      bool             `json:"enabled"`
	Rules        []GeoFencingRule `json:"rules"`
	WhitelistIPs []string         `json:"whitelist_ips"`
}

type GeoFencingRule struct {
	Country string   `json:"country"`
	Region  string   `json:"region,omitempty"`
	CIDRs   []string `json:"cidr_ranges"`
	Action  string   `json:"action"`
}

func (h *Handler) handleGeoFencingConfig(w http.ResponseWriter, r *http.Request) {
	// (#719 R76) whole-handler platform:admin gate (#713/#716 canon).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		result := GeoFencingConfig{
			Enabled: true,
			Rules: []GeoFencingRule{
				{Country: "US", CIDRs: []string{}, Action: "allow"},
				{Country: "CN", CIDRs: []string{}, Action: "deny"},
				{Country: "RU", CIDRs: []string{}, Action: "challenge"},
				{Country: "*", Region: "TOR_EXIT_NODES", CIDRs: []string{"203.0.113.0/24", "198.51.100.0/24"}, Action: "deny"},
			},
			WhitelistIPs: []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	case http.MethodPut:
		var req GeoFencingConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
		// (#719) field bounds + enums.
		if len(req.Rules) > 256 {
			writeError(w, http.StatusBadRequest, "rules exceed 256 entries")
			return
		}
		for _, rule := range req.Rules {
			if len(rule.Country) > 64 || len(rule.Region) > 64 || len(rule.Action) > 32 {
				writeError(w, http.StatusBadRequest, "rule country/region/action out of bounds")
				return
			}
			switch rule.Action {
			case "allow", "deny", "require_mfa", "step_up":
			default:
				writeError(w, http.StatusBadRequest, "rule.action must be allow|deny|require_mfa|step_up")
				return
			}
			if len(rule.CIDRs) > 32 {
				writeError(w, http.StatusBadRequest, "rule cidr_ranges exceed 32 entries")
				return
			}
			for _, c := range rule.CIDRs {
				if len(c) > 64 {
					writeError(w, http.StatusBadRequest, "cidr entry exceeds 64 chars")
					return
				}
			}
		}
		if len(req.WhitelistIPs) > 256 {
			writeError(w, http.StatusBadRequest, "whitelist_ips exceeds 256 entries")
			return
		}
		for _, ip := range req.WhitelistIPs {
			if len(ip) > 64 {
				writeError(w, http.StatusBadRequest, "whitelist_ip entry exceeds 64 chars")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "updated", "config": req})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
