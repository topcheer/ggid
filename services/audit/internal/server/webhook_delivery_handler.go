package httpserver

import (
	"fmt"
	"net/http"
	"strings"
)

// (#58 R31) RecordWebhookDelivery and the WebhookDelivery struct were removed:
// zero callers repo-wide, and the "adds a delivery record to PG" comment
// lied - the function only constructed a struct in memory and never touched
// the database. Delivery status/retry go through memMapRepo2 below.

func (s *HTTPServer) handleWebhookDelivery(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/audit/webhooks/")
	if strings.HasSuffix(path, "/retry") {
		webhookID := strings.TrimSuffix(path, "/retry")
		s.retryWebhookDelivery(w, r, webhookID)
		return
	}
	if path == "delivery-status" || path == "" {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		statusFilter := r.URL.Query().Get("status")
		if statusFilter == "" {
			statusFilter = "failed"
		}
		// Tenant context mandatory — delivery rows contain event payloads.
		callerTenant := r.Header.Get("X-Tenant-ID")
		if callerTenant == "" {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		var result []map[string]any
		if s.memMapRepo2 != nil {
			rows, err := s.memMapRepo2.ListJSONTenant(r.Context(), "webhook_deliveries", callerTenant, 1000)
			if err != nil {
				// (#621 R42) error was dropped: DB fault fabricated an empty 200
				// webhook deliveries list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load webhook deliveries")
				return
			}
			for _, row := range rows {
				if statusFilter != "all" && amGetString(row, "status") != statusFilter {
					continue
				}
				if tid := amGetString(row, "tenant_id"); tid != "" && tid != callerTenant {
					continue
				}
				result = append(result, row)
			}
		}
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"deliveries": result, "count": len(result)})
		return
	}
	writeJSONError(w, http.StatusNotFound, "not found")
}

func (s *HTTPServer) retryWebhookDelivery(w http.ResponseWriter, r *http.Request, webhookID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// In PG-backed mode, retry updates the delivery status.
	// Tenant context mandatory — rows are matched and mutated.
	callerTenant := r.Header.Get("X-Tenant-ID")
	if callerTenant == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	retried := 0
	if s.memMapRepo2 != nil {
		rows, err := s.memMapRepo2.ListJSONTenant(r.Context(), "webhook_deliveries", callerTenant, 1000)
		if err != nil {
			// (#621 R42) error was dropped: DB fault fabricated an empty 200
			// webhook deliveries list.
			writeJSONError(w, http.StatusInternalServerError, "failed to load webhook deliveries")
			return
		}
		for _, row := range rows {
			if amGetString(row, "webhook_id") != webhookID {
				continue
			}
			if tid := amGetString(row, "tenant_id"); tid != "" && tid != callerTenant {
				continue
			}
			if amGetString(row, "status") == "delivered" {
				continue
			}
			row["status"] = "retrying"
			// (#58 R31) StoreJSON's error was discarded - on a table without
			// the data column every retry silently reported success while
			// persisting nothing. Fail honestly instead.
			if serr := s.memMapRepo2.StoreJSON(r.Context(), "webhook_deliveries", amGetString(row, "id"), row); serr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist retry state")
				return
			}
			retried++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "retrying", "webhook_id": webhookID,
		"retried_count": retried, "failed": []map[string]string{},
		"next_check": fmt.Sprintf("%ds", 30),
	})
}
