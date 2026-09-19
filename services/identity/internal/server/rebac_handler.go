package server

import (
	"encoding/json"
	"net/http"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// handleReBACTuples routes tuple CRUD.
// POST   /api/v1/identity/tuples — write tuple
// GET    /api/v1/identity/tuples — list tuples (filter by namespace/object/relation/subject)
// DELETE /api/v1/identity/tuples — delete tuple
func (h *HTTPHandler) handleReBACTuples(w http.ResponseWriter, r *http.Request) {
	// SECURITY (#207 R81): tuples ARE the authorization data - writing or
	// deleting them is a privilege primitive, admin-only. Reads (list) stay
	// open to authenticated tenant users. Mirrors the did/secret-broker
	// in-service gate family (#87/#106); the gateway prefix entry is the
	// outer layer, this is the inner one for directly-routed muxes.
	if (r.Method == http.MethodPost || r.Method == http.MethodDelete) &&
		!sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodPost:
		h.rebacWriteTuple(w, r)
	case http.MethodGet:
		h.rebacListTuples(w, r)
	case http.MethodDelete:
		h.rebacDeleteTuple(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleReBACCheck checks a permission.
// POST /api/v1/identity/check
func (h *HTTPHandler) handleReBACCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	h.rebacCheck(w, r)
}

func (h *HTTPHandler) rebacCheck(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	var req CheckRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.TenantID = tc.TenantID

	if req.Namespace == "" || req.Object == "" || req.Relation == "" || req.Subject == "" {
		writeJSONError(w, http.StatusBadRequest, "namespace, object, relation, and subject are required")
		return
	}

	if h.rebacRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"relations": []any{}, "count": 0})
		return
	}

	resp := h.rebacRepo.Check(r.Context(), req)
	writeJSON(w, http.StatusOK, resp)
}

func (h *HTTPHandler) rebacWriteTuple(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	var req struct {
		Namespace string `json:"namespace"`
		Object    string `json:"object"`
		Relation  string `json:"relation"`
		Subject   string `json:"subject"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Namespace == "" || req.Object == "" || req.Relation == "" || req.Subject == "" {
		writeJSONError(w, http.StatusBadRequest, "namespace, object, relation, and subject are required")
		return
	}

	tuple := &RelationTuple{
		TenantID:  tc.TenantID,
		Namespace: req.Namespace,
		Object:    req.Object,
		Relation:  req.Relation,
		Subject:   req.Subject,
	}

	if err := h.rebacRepo.WriteTuple(r.Context(), tuple); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to write tuple")
		return
	}

	// (#904 R38) propagate the write: drop cached check results for this
	// object so grant/revoke decisions are visible immediately instead of
	// riding out the 60s TTL (negative cache included).
	if h.rebacCache != nil {
		h.rebacCache.InvalidateOnWrite(r.Context(), tc.TenantID.String(), req.Namespace, req.Object)
	}

	writeJSON(w, http.StatusCreated, tuple)
}

func (h *HTTPHandler) rebacListTuples(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	ns := r.URL.Query().Get("namespace")
	obj := r.URL.Query().Get("object")
	rel := r.URL.Query().Get("relation")
	subj := r.URL.Query().Get("subject")

	tuples, err := h.rebacRepo.ReadTuples(r.Context(), tc.TenantID, ns, obj, rel, subj)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list tuples")
		return
	}
	if tuples == nil {
		tuples = []*RelationTuple{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tuples": tuples, "total": len(tuples)})
}

func (h *HTTPHandler) rebacDeleteTuple(w http.ResponseWriter, r *http.Request) {
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	var req struct {
		Namespace string `json:"namespace"`
		Object    string `json:"object"`
		Relation  string `json:"relation"`
		Subject   string `json:"subject"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := h.rebacRepo.DeleteTuple(r.Context(), tc.TenantID, req.Namespace, req.Object, req.Relation, req.Subject); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to delete tuple")
		return
	}

	// (#904 R38) same propagation contract as the write arm: a revoke must
	// not keep serving stale allowed=true from the cache.
	if h.rebacCache != nil {
		h.rebacCache.InvalidateOnWrite(r.Context(), tc.TenantID.String(), req.Namespace, req.Object)
	}

	w.WriteHeader(http.StatusNoContent)
}

// SetReBACRepo injects the ReBAC tuple repository.
func (h *HTTPHandler) SetReBACRepo(repo *relationTupleRepo) {
	h.rebacRepo = repo
}

// suppress unused import warning
var _ = uuid.Nil
