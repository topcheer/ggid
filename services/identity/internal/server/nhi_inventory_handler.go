package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// (#577 R27) the inventory/orphans/decommission surface used to run on the
// in-memory NHILifecycleService (constructor-hardcoded NHIInMemoryBackend:
// Register/Decommission no-ops, List always empty) while the fully
// tenant-scoped NHIPGRepo was wired on the same handler for the risk
// family. Inventory answered literal null, orphans reported a false
// "none", and decommission returned 200 {disabled:true} for ANY id.
// All three now hit the real PG store with the caller's tenant.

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
	tenantID, ok := nhiTenant(w, r)
	if !ok {
		return
	}
	// (#890 R30) type/status/limit/offset are pushed down to SQL instead of
	// materializing the full tenant inventory per request.
	// (#894 R31) limit/offset are strict: strconv.Atoi rejects partial
	// numeric junk ("200abc") and non-numerics with an explicit 400 - the
	// earlier lenient Sscanf parse silently rewrote page sizes on typos
	// (attribute-history is the strict-query canon in this service).
	f := NHIListFilter{Type: r.URL.Query().Get("type"), Status: r.URL.Query().Get("status")}
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSONError(w, http.StatusBadRequest, "invalid limit param")
			return
		}
		f.Limit = n
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid offset param")
			return
		}
		f.Offset = n
	}
	list, err := h.nhiPGRepo.ListNHI(r.Context(), tenantID, f)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "nhi inventory query failed")
		return
	}
	if list == nil {
		list = []map[string]any{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(list)
}

func (h *HTTPHandler) handleNHIOrphans(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#580 R28 sa-53) siblings (inventory/decommission) are admin-gated;
	// the stale-NHI enumeration surface must not be the open one.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	tenantID, ok := nhiTenant(w, r)
	if !ok {
		return
	}
	orphans, err := h.nhiPGRepo.ListOrphans(r.Context(), tenantID, 90)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "nhi orphan scan failed")
		return
	}
	if orphans == nil {
		orphans = []map[string]any{}
	}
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
	// (#894 R31) the /nhi/ subtree is also the only mux entry for
	// GET /nhi/{id}/risk: the documented per-NHI risk read used to fall
	// through to the POST check below and 405'd unconditionally. Delegate
	// to the risk family (same admin gate) before the method check.
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/risk") {
		h.handleNHIRisk(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tenantID, ok := nhiTenant(w, r)
	if !ok {
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	if len(parts) < 1 {
		writeJSONError(w, http.StatusBadRequest, "nhi id required")
		return
	}
	id := parts[len(parts)-1]
	// Real store, real semantics: unknown id -> 404, storage down -> 503,
	// success carries the honest result (no fabricated token/audit claims,
	// #306 R125 fields preserved).
	if err := h.nhiPGRepo.DecommissionNHI(r.Context(), tenantID, id); err != nil {
		switch {
		case errors.Is(err, ErrNHINotFound):
			writeJSONError(w, http.StatusNotFound, "nhi not found")
		case errors.Is(err, ErrNHIStorageUnavailable):
			writeJSONError(w, http.StatusServiceUnavailable, "nhi storage unavailable")
		default:
			writeJSONError(w, http.StatusInternalServerError, "decommission failed")
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]any{
		"id":             id,
		"tokens_revoked": 0,
		"disabled":       true,
		"audited":        false,
	})
}

// nhiTenant extracts and validates the caller tenant (fail-closed 400 on
// missing/invalid header, matching the users-family injectTenant gate).
func nhiTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	raw := r.Header.Get("X-Tenant-ID")
	if raw == "" {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return uuid.Nil, false
	}
	return id, true
}
