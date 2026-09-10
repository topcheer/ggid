package server

import (
	ggidtenant "github.com/ggid/ggid/pkg/tenant"

	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type AttributeChange struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	Field     string    `json:"field"`
	OldValue  string    `json:"old_value"`
	NewValue  string    `json:"new_value"`
	ChangedBy string    `json:"changed_by"`
	ChangedAt time.Time `json:"changed_at"`
}

func RecordAttributeChange(tenantID, userID, field, oldVal, newVal, changedBy string) {
	c := &AttributeChange{
		ID: uuid.New().String(), UserID: userID, Field: field,
		OldValue: oldVal, NewValue: newVal, ChangedBy: changedBy,
		ChangedAt: time.Now().UTC(),
	}
	if globalIdentityMap != nil {
		data := map[string]any{
			"user_id": c.UserID, "field": c.Field, "old_value": c.OldValue,
			"new_value": c.NewValue, "changed_by": c.ChangedBy,
		}
		// (#401 R207) the table has carried a tenant_id column since the
		// schema was created but the writer never populated it - store it so
		// the reader can scope rows (cross-tenant reads otherwise leak PII).
		if tenantID != "" {
			data["tenant_id"] = tenantID
		}
		globalIdentityMap.Store(nil, "identity_attribute_history", c.ID, data)
	}
}

var globalIdentityMap *identityPolicyMapRepo

func SetGlobalIdentityMap(repo *identityPolicyMapRepo) {
	globalIdentityMap = repo
}

func (h *HTTPHandler) handleAttributeHistory(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	field := r.URL.Query().Get("field")
	// (#401 R207) fail-closed tenant scoping, mirroring the R158 delegation
	// sibling: rows are matched on caller tenant in addition to user_id.
	tc, tcErr := ggidtenant.FromContext(ctx)
	if tcErr != nil || tc == nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	var result []map[string]any
	if h.identityPolicyMap != nil {
		rows, lerr := h.identityPolicyMap.List(r.Context(), "identity_attribute_history")
		if lerr != nil {
			// (#465 R259 sibling, sa-174 census) fabricated-success fix.
			writeJSONError(w, http.StatusInternalServerError, "failed to list attribute history")
			return
		}
		for _, row := range rows {
			if rowTenant := getString(row, "tenant_id"); rowTenant != "" && rowTenant != tc.TenantID.String() {
				continue
			}
			if getString(row, "user_id") != userID.String() {
				continue
			}
			if field != "" && getString(row, "field") != field {
				continue
			}
			result = append(result, row)
		}
	}
	if result == nil {
		result = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"user_id": userID.String(), "changes": result, "count": len(result)})
}
