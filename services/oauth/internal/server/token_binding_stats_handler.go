package server

import (
	"net/http"
)

type BindingMethodStat struct {
	Method string  `json:"method"`
	Count  int     `json:"count"`
	Pct    float64 `json:"pct"`
}

type ClientBindingStat struct {
	ClientID       string   `json:"client_id"`
	ClientName     string   `json:"client_name"`
	Bound          int      `json:"bound_tokens"`
	Unbound        int      `json:"unbound_tokens"`
	BindingMethods []string `json:"binding_methods"`
	Compliant      bool     `json:"compliant"`
}

type TokenBindingStats struct {
	TotalTokens    int                 `json:"total_tokens"`
	BoundTokens    int                 `json:"bound_tokens"`
	UnboundTokens  int                 `json:"unbound_tokens"`
	CompliancePct  float64             `json:"compliance_pct"`
	BindingMethods []BindingMethodStat `json:"binding_methods"`
	ByClient       []ClientBindingStat `json:"by_client"`
	GeneratedAt    string              `json:"generated_at"`
}

// (#53 batch 4, R145) previously returned fabricated demo data for ANY
// caller; now admin-gated with an honest 501 until a real store exists.
func handleTokenBindingStats(w http.ResponseWriter, r *http.Request) {
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	writeJSONError(w, r, http.StatusNotImplemented,
		"token binding statistics is not implemented; this endpoint previously returned fabricated demo data")
}
