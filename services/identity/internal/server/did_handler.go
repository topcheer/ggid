package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/service"
)

var didResolver = service.NewDIDResolver(30 * time.Minute)

// didActiveCache tracks active DIDs for quick listing (backed by PG).
var didActiveCache sync.Map

func (h *HTTPHandler) handleDIDRoute(w http.ResponseWriter, r *http.Request) {
	// (#106 R45) SECURITY: register/deactivate mutate a GLOBAL registry and
	// list dumps every tenant's DIDs - they were reachable by any
	// authenticated user (no gateway admin prefix, no in-service gate).
	// Mutation + listing are admin-only; unauthenticated resolve stays open.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) && (r.Method == http.MethodPost || r.Method == http.MethodDelete || strings.HasSuffix(r.URL.Path, "/dids")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if r.Method == http.MethodPost {
		h.handleDIDRegister(w, r)
		return
	}
	if r.Method == http.MethodDelete {
		h.handleDIDDeactivate(w, r)
		return
	}
	h.handleDIDResolve(w, r)
}

func (h *HTTPHandler) handleDIDResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	if len(parts) < 1 {
		writeJSONError(w, http.StatusBadRequest, "did required")
		return
	}
	did := parts[len(parts)-1]
	doc, err := didResolver.ResolveDID(did)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "DID not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(doc)
}

func (h *HTTPHandler) handleDIDList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var dids []string
	if h.identityPolicyMap != nil {
		rows, lerr := h.identityPolicyMap.List(r.Context(), "identity_did_registry")
		if lerr != nil {
			// (#465 R259 sibling, sa-174 census) fabricated-success fix.
			writeJSONError(w, http.StatusInternalServerError, "failed to list did registry")
			return
		}
		for _, row := range rows {
			if did, ok := row["id"].(string); ok {
				dids = append(dids, did)
			}
		}
	}
	if dids == nil {
		dids = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(dids)
}

func (h *HTTPHandler) handleDIDRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		DID string `json:"did"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.DID == "" {
		writeJSONError(w, http.StatusBadRequest, "did required")
		return
	}
	didActiveCache.Store(req.DID, true)
	if h.identityPolicyMap != nil {
		// (#524 R304) tenant-bound write (StoreWithTenant canon #259 R105):
		// the old plain Store left tenant_id NULL, which the tenant-scoped
		// delete below cannot match.
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr != nil {
			writeJSONError(w, http.StatusBadRequest, "tenant context required")
			return
		}
		h.identityPolicyMap.StoreWithTenant(r.Context(), "identity_did_registry", req.DID, tc.TenantID, map[string]any{"active": true})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "registered", "did": req.DID})
}

func (h *HTTPHandler) handleDIDDeactivate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	if len(parts) < 1 {
		writeJSONError(w, http.StatusBadRequest, "did required")
		return
	}
	did := parts[len(parts)-1]
	didActiveCache.Delete(did)
	if h.identityPolicyMap != nil {
		// (#524 R304) tenant-scoped delete: bare Delete crossed tenants.
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr != nil {
			writeJSONError(w, http.StatusBadRequest, "tenant context required")
			return
		}
		h.identityPolicyMap.DeleteWithTenant(r.Context(), "identity_did_registry", did, tc.TenantID)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "deactivated", "did": did})
}
