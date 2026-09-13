package server

import (
	"encoding/json"
	"github.com/google/uuid"
	"net/http"
	"strings"

	"github.com/ggid/ggid/services/identity/internal/service"
)

var nhiSvc = service.NewNHILifecycleService()

func (h *HTTPHandler) handleNHIInventory(w http.ResponseWriter, r *http.Request) {
	// (#306 R125 sa-223) the bare route /api/v1/identity/nhi (no trailing
	// slash) escapes the gateway's exact-or-slash anchored prefix - the
	// in-service gate closes it.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	nhiType := r.URL.Query().Get("type")
	status := r.URL.Query().Get("status")

	all := nhiSvc.ListNHI()
	var filtered []service.NHIIdentity
	for _, n := range all {
		if nhiType != "" && n.Type != nhiType {
			continue
		}
		if status != "" && n.Status != status {
			continue
		}
		filtered = append(filtered, n)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(filtered)
}

func (h *HTTPHandler) handleNHIOrphans(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	orphans := nhiSvc.DetectOrphans(90)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(orphans)
}

func (h *HTTPHandler) handleNHIDecommission(w http.ResponseWriter, r *http.Request) {
	// (#306 R125) the decommission arm is the ungated sibling of the #303
	// risk family (registered one line below the gated routes): mutating
	// NHI lifecycle state is admin-only regardless of the backend being
	// in-memory today.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	if len(parts) < 1 {
		writeJSONError(w, http.StatusBadRequest, "nhi id required")
		return
	}
	id := parts[len(parts)-1]
	// (#573 E1 R328) tenant flows to the repo as a bound parameter.
	tenantID, _ := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	result, dErr := nhiSvc.DecommissionNHI(tenantID, id)
	if dErr != nil {
		// (#488 R277) backend failure is a 500, not a 404.
		writeJSONError(w, http.StatusInternalServerError, "decommission failed")
		return
	}
	if result == nil {
		writeJSONError(w, http.StatusNotFound, "nhi not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(result)
}
