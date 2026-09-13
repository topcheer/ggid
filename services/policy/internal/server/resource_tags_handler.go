package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type ResourceTag struct {
	ID        string            `json:"id"`
	Resource  string            `json:"resource"`
	Tags      map[string]string `json:"tags"`
	CreatedAt time.Time         `json:"created_at"`
}

func (s *HTTPServer) handleResourceTags(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Resource string            `json:"resource"`
			Tags     map[string]string `json:"tags"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.Resource == "" || len(req.Tags) == 0 {
			writeJSONError(w, http.StatusBadRequest, "resource and tags required")
			return
		}
		// (#552 C6 R318) element caps mirroring the webhook-events canon
		// (provisioning_webhooks_handler 32/64): a 1MB body could otherwise
		// stuff ~50k pairs into the shared policy store.
		if len(req.Resource) > 256 || len(req.Tags) > 64 {
			writeJSONError(w, http.StatusBadRequest, "resource too long or too many tags (max 256 chars, 64 tags)")
			return
		}
		for k, v := range req.Tags {
			if len(k) > 64 || len(v) > 256 {
				writeJSONError(w, http.StatusBadRequest, "tag keys max 64 chars, values max 256 chars")
				return
			}
		}
		tag := &ResourceTag{ID: uuid.New().String(), Resource: req.Resource, Tags: req.Tags, CreatedAt: time.Now().UTC()}
		if s.policyMap != nil {
			// (#571 F3 R326) store the caller tenant: the old row carried no
			// tenant and ON CONFLICT let a foreign tenant overwrite it (BOLA).
			storeErr := s.policyMap.Store(r.Context(), "policy_resource_tags", req.Resource, map[string]any{
				"id": tag.ID, "resource": tag.Resource, "tags": tag.Tags, "tenant_id": callerTenant(r),
			})
			if storeErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "policy store unavailable")
				return
			}
		}
		writeJSON(w, http.StatusCreated, tag)
	case http.MethodGet:
		// (#571 F3 R326) tenant guard: the old GET returned any tenant's row.
		resource := r.URL.Query().Get("resource")
		if resource != "" && s.policyMap != nil {
			row, _ := s.policyMap.Get(r.Context(), "policy_resource_tags", resource)
			if row != nil && rowMatchesTenant(row, callerTenant(r)) {
				writeJSON(w, http.StatusOK, row)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"resource": resource, "tags": map[string]string{}})
			return
		}
		var result []map[string]any
		if s.policyMap != nil {
			rows, err := s.policyMap.List(r.Context(), "policy_resource_tags")
			if err != nil {
				// (#622 R42) error was dropped: DB fault fabricated an empty 200 list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load records")
				return
			}
			// (#571 F3 R326) List previously returned EVERY tenant's rows.
			ct := callerTenant(r)
			for _, row := range rows {
				if rowMatchesTenant(row, ct) {
					result = append(result, row)
				}
			}
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"tags": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
