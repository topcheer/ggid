package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// DashboardWidget defines a custom dashboard widget configuration.
type DashboardWidget struct {
	ID              string    `json:"id"`
	DashboardID     string    `json:"dashboard_id"`
	Title           string    `json:"title"`
	Query           string    `json:"query"`
	ChartType       string    `json:"chart_type"`
	RefreshInterval int       `json:"refresh_interval"`
	Position        int       `json:"position"`
	CreatedAt       time.Time `json:"created_at"`
}

func (s *HTTPServer) handleDashboardWidgets(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/audit/dashboards/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[1] != "widgets" {
		writeJSONError(w, http.StatusBadRequest, "invalid path")
		return
	}
	dashboardID := parts[0]
	widgetID := r.URL.Query().Get("widget_id")
	// (#534 B3 R310) shape gate: dashboard/widget ids are free-form string
	// keys (not uuids), but empty or overlong ids must answer 400 instead of
	// flowing into StoreJSON/list predicates.
	if dashboardID == "" || len(dashboardID) > 128 || widgetID != "" && len(widgetID) > 128 {
		writeJSONError(w, http.StatusBadRequest, "invalid dashboard or widget id")
		return
	}
	// (#768 R499) widgets previously attached to any dashboard string key
	// with no tenant scoping: a cross-tenant admin could read (and write
	// over) another tenant's "main"-style widgets. Fail-closed tenant from
	// the gateway-injected header, same family as aggregation_handler #84.
	tenantID := r.Header.Get("X-Tenant-ID")
	if _, err := uuid.Parse(tenantID); err != nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}

	switch r.Method {
	case http.MethodPost:
		var req struct {
			Title           string `json:"title"`
			Query           string `json:"query"`
			ChartType       string `json:"chart_type"`
			RefreshInterval int    `json:"refresh_interval"`
			Position        int    `json:"position"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Title == "" {
			writeJSONError(w, http.StatusBadRequest, "title is required")
			return
		}
		// (#483(D) R275) Position was completely unvalidated and
		// refresh_interval had only a lower default - bound both.
		if req.Position < 0 || req.Position > 10000 {
			writeJSONError(w, http.StatusBadRequest, "position must be between 0 and 10000")
			return
		}
		if req.RefreshInterval > 86400 { // upper: 1 day
			writeJSONError(w, http.StatusBadRequest, "refresh_interval must be <= 86400 seconds")
			return
		}
		if req.ChartType == "" {
			req.ChartType = "line"
		}
		if req.RefreshInterval <= 0 {
			req.RefreshInterval = 60
		}
		widget := &DashboardWidget{
			ID: uuid.New().String(), DashboardID: dashboardID, Title: req.Title,
			Query: req.Query, ChartType: req.ChartType,
			RefreshInterval: req.RefreshInterval, Position: req.Position,
			CreatedAt: time.Now().UTC(),
		}
		if s.memMapRepo2 != nil {
			s.memMapRepo2.StoreJSON(r.Context(), "dashboard_widgets", widget.ID, map[string]any{
				"tenant_id": tenantID, "dashboard_id": widget.DashboardID, "title": widget.Title,
				"query": widget.Query, "chart_type": widget.ChartType,
				"refresh_interval": widget.RefreshInterval, "position": widget.Position,
			})
		}
		writeJSON(w, http.StatusCreated, map[string]any{"widget": widget})

	case http.MethodGet:
		var result []*DashboardWidget
		if s.memMapRepo2 != nil {
			// (#459 R251) predicate read: rows are filtered by dashboard_id
			// in SQL now (was: full-table scan + Go-side match).
			// (#502 R289) error was discarded - a failed read surfaced as
			// 200 with an empty widget list.
			rows, lerr := s.memMapRepo2.ListJSONByColumn(r.Context(), "dashboard_widgets", "dashboard_id", dashboardID, 1000)
			if lerr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to list widgets")
				return
			}
			for _, row := range rows {
				if amGetString(row, "dashboard_id") != dashboardID {
					continue // belt-and-suspenders: SQL already filtered
				}
				// (#768 R499) tenant predicate: legacy rows without a
				// tenant_id are invisible to scoped readers (they predate
				// tenant tagging; a platform cleanup can backfill).
				if amGetString(row, "tenant_id") != tenantID {
					continue
				}
				result = append(result, &DashboardWidget{
					ID: amGetString(row, "id"), DashboardID: amGetString(row, "dashboard_id"),
					Title: amGetString(row, "title"), Query: amGetString(row, "query"),
					ChartType: amGetString(row, "chart_type"),
				})
			}
		}
		if result == nil {
			result = []*DashboardWidget{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"widgets": result, "count": len(result)})

	case http.MethodDelete:
		if widgetID == "" {
			writeJSONError(w, http.StatusBadRequest, "widget_id is required")
			return
		}
		if s.memMapRepo2 != nil {
			// (#771 R500 + R501) #768 regression (sa-105): the DELETE path had
			// no tenant predicate while GET/POST got one. R501 (sa-109): the
			// first fix read back via ListJSONByColumn("id"), which matches
			// data->>'id' - but POST stores no "id" key inside the JSON body,
			// so the read NEVER matched and every DELETE 404'd. Use GetJSON
			// (WHERE id = $1, the PK column, O(1)) instead.
			rec, gerr := s.memMapRepo2.GetJSON(r.Context(), "dashboard_widgets", widgetID)
			if gerr != nil || rec == nil {
				writeJSONError(w, http.StatusNotFound, "widget not found")
				return
			}
			if amGetString(rec, "tenant_id") != tenantID {
				// Not this tenant's widget (or a legacy untagged row) - do not
				// reveal existence, answer as not found.
				writeJSONError(w, http.StatusNotFound, "widget not found")
				return
			}
			// (#502 R289) the delete error was ignored and 204 written
			// unconditionally.
			if derr := s.memMapRepo2.DeleteJSON(r.Context(), "dashboard_widgets", widgetID); derr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to delete widget")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func amGetString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

// amGetInt extracts an int from a map value that may be int or float64 (JSONB).
func amGetInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func amGetBool(m map[string]any, key string) bool {
	if v, ok := m[key]; ok {
		switch val := v.(type) {
		case bool:
			return val
		case string:
			return val == "true"
		}
	}
	return false
}
