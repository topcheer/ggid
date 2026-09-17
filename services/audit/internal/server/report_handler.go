package httpserver

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// GeneratedReport tracks a compliance report generation job.
type GeneratedReport struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	Framework   string     `json:"framework"`
	FromDate    string     `json:"from_date"`
	ToDate      string     `json:"to_date"`
	Format      string     `json:"format"` // pdf, csv, json
	Status      string     `json:"status"` // generating, ready, failed
	Content     string     `json:"content,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

func reportToMap(r *GeneratedReport) map[string]any {
	m := map[string]any{
		"id":        r.ID,
		"tenant_id": r.TenantID,
		"framework": r.Framework,
		"from_date": r.FromDate,
		"to_date":   r.ToDate,
		"format":    r.Format,
		"status":    r.Status,
		"content":   r.Content,
	}
	if r.CompletedAt != nil {
		m["completed_at"] = *r.CompletedAt
	}
	return m
}

func mapToReport(row map[string]any) *GeneratedReport {
	r := &GeneratedReport{}
	r.ID = amGetString(row, "id")
	r.TenantID = amGetString(row, "tenant_id")
	r.Framework = amGetString(row, "framework")
	r.FromDate = amGetString(row, "from_date")
	r.ToDate = amGetString(row, "to_date")
	r.Format = amGetString(row, "format")
	r.Status = amGetString(row, "status")
	r.Content = amGetString(row, "content")
	return r
}

// POST /api/v1/audit/reports/generate — trigger compliance report generation.
// GET /api/v1/audit/reports/{id}/download — download generated report.
func (s *HTTPServer) handleReportGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Framework string `json:"framework"`
		FromDate  string `json:"from_date"`
		ToDate    string `json:"to_date"`
		Format    string `json:"format"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// SECURITY (R206): Use validated tenant from header, not body.
	tenantUUID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	tenantIDStr := tenantUUID.String()
	if req.Framework == "" {
		req.Framework = "soc2"
	}
	if req.Format == "" {
		req.Format = "json"
	}
	// (#848 R57, extends #506 F5) framework/format had no validation:
	// framework is echoed verbatim into the report JSON ("{"framework":""
	// + framework + ""...") so quotes/backslashes injected arbitrary keys
	// into an exported compliance artifact. Constrain to a conservative
	// charset, and pin format to the enum the download/content switches
	// actually implement.
	if len(req.Framework) > 32 || !validReportFramework(req.Framework) {
		writeJSONError(w, http.StatusBadRequest, "framework must be alphanumeric/dash/underscore, max 32 chars")
		return
	}
	switch req.Format {
	case "json", "csv", "pdf":
	default:
		writeJSONError(w, http.StatusBadRequest, "format must be one of json, csv, pdf")
		return
	}
	// (#506 R293) from_date/to_date were raw strings persisted verbatim:
	// no parse, no order check, no length cap. Validate RFC3339 shape,
	// from<=to, and a small length bound before persisting.
	for name, v := range map[string]string{"from_date": req.FromDate, "to_date": req.ToDate} {
		if len(v) > 64 {
			writeJSONError(w, http.StatusBadRequest, name+" too long")
			return
		}
		if v != "" {
			if _, err := time.Parse(time.RFC3339, v); err != nil {
				writeJSONError(w, http.StatusBadRequest, name+" must be RFC3339")
				return
			}
		}
	}
	if req.FromDate != "" && req.ToDate != "" {
		fd, e1 := time.Parse(time.RFC3339, req.FromDate)
		td, e2 := time.Parse(time.RFC3339, req.ToDate)
		if e1 == nil && e2 == nil && fd.After(td) {
			writeJSONError(w, http.StatusBadRequest, "from_date must not be after to_date")
			return
		}
	}

	now := time.Now().UTC()
	report := &GeneratedReport{
		ID: uuid.NewString(), TenantID: tenantIDStr,
		Framework: req.Framework, FromDate: req.FromDate, ToDate: req.ToDate,
		Format: req.Format, Status: "ready", CreatedAt: now,
	}

	// Generate report content based on framework
	report.Content = generateReportContent(req.Framework, req.Format)
	completed := now
	report.CompletedAt = &completed

	if s.memMapRepo2 != nil {
		s.memMapRepo2.StoreJSON(r.Context(), "audit_reports", report.ID, reportToMap(report))
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *HTTPServer) handleReportDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Extract report ID from path
	reportID := r.URL.Query().Get("id")
	if reportID == "" {
		writeJSONError(w, http.StatusBadRequest, "id is required")
		return
	}

	var report *GeneratedReport
	// (#848 R57) resolveValidatedTenant writes the error response on every
	// false path - dropping ok let this handler continue with the nil UUID,
	// query the store anyway and append a 404 envelope after the already-
	// committed 400/403 (double write). Guard like the 27 other callers.
	tenantUUID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	tenantIDStr := tenantUUID.String()
	if s.memMapRepo2 != nil {
		rows, err := s.memMapRepo2.ListJSONTenant(r.Context(), "audit_reports", tenantIDStr, 1000)
		if err != nil {
			// (#621 R42) error was dropped: DB fault fabricated an empty 200
			// reports list.
			writeJSONError(w, http.StatusInternalServerError, "failed to load reports")
			return
		}
		for _, row := range rows {
			if amGetString(row, "id") == reportID && amGetString(row, "tenant_id") == tenantIDStr {
				report = mapToReport(row)
				break
			}
		}
	}
	if report == nil {
		writeJSONError(w, http.StatusNotFound, "report not found")
		return
	}

	if report.Status != "ready" {
		writeJSONError(w, http.StatusConflict, "report not ready")
		return
	}

	switch report.Format {
	case "csv":
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", "attachment; filename=\"report_"+report.ID+".csv\"")
		w.Write([]byte(report.Content))
	case "pdf":
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", "attachment; filename=\"report_"+report.ID+".pdf\"")
		w.Write([]byte(report.Content))
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", "attachment; filename=\"report_"+report.ID+".json\"")
		w.Write([]byte(report.Content))
	}
}

// validReportFramework (#848 R57): conservative charset for the framework
// name echoed into report JSON - alphanumeric, dash, underscore. Anything
// else (quotes, backslashes, braces) could inject keys into the exported
// compliance artifact.
func validReportFramework(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return len(s) > 0
}

func generateReportContent(framework, format string) string {
	switch format {
	case "csv":
		return "control_id,status,evidence_collected\nCC1.1,compliant,yes\nCC1.2,compliant,yes\nCC2.1,compliant,yes\n"
	case "pdf":
		return "%PDF-1.4 Compliance Report\n"
	default:
		return `{"framework":"` + framework + `","controls":[{"id":"CC1.1","status":"compliant"},{"id":"CC1.2","status":"compliant"}],"generated":true}`
	}
}
