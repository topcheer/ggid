package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

type Attestation struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	Status      string     `json:"status"`
	RequestedAt time.Time  `json:"requested_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	ExpiresAt   time.Time  `json:"expires_at"`
}

func (h *HTTPHandler) handleAttest(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		ExpiryDays int `json:"expiry_days"`
	}
	if r.ContentLength > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	if req.ExpiryDays <= 0 {
		req.ExpiryDays = 30
	}
	// (#528 D2 R307) mirror the retention canon (30..3650): unbounded
	// ExpiryDays overflowed int64 nanoseconds at ~106,751 days (wrapping
	// negative = expires in the past) and produced 274-year attestations
	// at 100k days - both persisted via the tenant-bound map write.
	if req.ExpiryDays > 3650 {
		writeJSONError(w, http.StatusBadRequest, "expiry_days must be between 1 and 3650")
		return
	}
	now := time.Now().UTC()
	a := &Attestation{
		ID: uuid.New().String(), UserID: userID.String(),
		Status: "pending", RequestedAt: now,
		ExpiresAt: now.Add(time.Duration(req.ExpiryDays) * 24 * time.Hour),
	}
	if h.identityPolicyMap != nil {
		// (#264 R108) tenant-bound write: the old Store never recorded the
		// tenant, and the pending list had no tenant predicate - tenant A's
		// admin saw every tenant's pending attestations.
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr != nil {
			writeJSONError(w, http.StatusBadRequest, "tenant context required")
			return
		}
		if err := h.identityPolicyMap.StoreWithTenant(r.Context(), "identity_attestations", a.ID, tc.TenantID, map[string]any{
			"user_id": a.UserID, "status": a.Status,
			"requested_at": a.RequestedAt, "expires_at": a.ExpiresAt,
		}); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to persist attestation")
			return
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"status": "requested", "attestation_id": a.ID,
		"user_id": userID.String(), "expires_at": a.ExpiresAt.Format(time.RFC3339),
	})
}

func (h *HTTPHandler) handleAttestationPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var result []map[string]any
	if h.identityPolicyMap != nil {
		// (#264 R108) tenant-scoped list (was: platform-wide).
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr != nil {
			writeJSONError(w, http.StatusBadRequest, "tenant context required")
			return
		}
		rows, lerr := h.identityPolicyMap.ListForTenant(r.Context(), "identity_attestations", tc.TenantID)
		if lerr != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to list attestations")
			return
		}
		for _, row := range rows {
			if getString(row, "status") == "pending" {
				result = append(result, row)
			}
		}
	}
	if result == nil {
		result = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"attestations": result, "count": len(result)})
}
