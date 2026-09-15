package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/tenant"
)

// ExportJobV2 represents an on-demand audit data export job for the frontend exports page.
type ExportJobV2 struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Format    string    `json:"format"`
	Status    string    `json:"status"` // pending, running, completed, failed
	CreatedAt time.Time `json:"created_at"`
	Size      int64     `json:"size"`
	Records   int       `json:"records"`
	TenantID  string    `json:"-"` // internal: tenant isolation
}

var (
	exportJobsV2Mu sync.RWMutex
	exportJobsV2   = []ExportJobV2{}
)

// GET/POST /api/v1/audit/exports
// GET /api/v1/audit/exports/{id}/download
// Routed via gateway /api/v1/exports prefix → audit service.
func (s *HTTPServer) handleExportsV2(w http.ResponseWriter, r *http.Request) {
	tc, err := tenant.FromContext(r.Context())
	tenantIDStr := ""
	if err == nil && tc != nil {
		tenantIDStr = tc.TenantID.String()
	}
	switch {
	case r.URL.Path == "/api/v1/audit/exports" && r.Method == http.MethodGet:
		exportJobsV2Mu.RLock()
		var tenantJobs []ExportJobV2
		for _, job := range exportJobsV2 {
			if job.TenantID == tenantIDStr {
				tenantJobs = append(tenantJobs, job)
			}
		}
		exportJobsV2Mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"exports": tenantJobs, "total": len(tenantJobs)})

	case r.URL.Path == "/api/v1/audit/exports" && r.Method == http.MethodPost:
		var req struct {
			Name   string `json:"name"`
			Format string `json:"format"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.Format == "" {
			req.Format = "csv"
		}
		// (#701 R70) enum gate mirroring the #528 D4 canon (sibling
		// export_schedule_handler gates json|csv; this face was missed).
		if req.Format != "json" && req.Format != "csv" {
			writeJSONError(w, http.StatusBadRequest, "format must be json or csv")
			return
		}
		// (#715 R74 sa-39 P2-2) name rides whole into the in-memory job table
		// and the GET list echo - #702 capped entry COUNT, not per-entry size
		// (1000 x ~1MB ≈ 1GB). Sibling canon: incident title 255, alert rule
		// name 128.
		if len(req.Name) > 255 {
			writeJSONError(w, http.StatusBadRequest, "name too long (max 255)")
			return
		}
		job := ExportJobV2{
			ID:        fmt.Sprintf("exp-%d", time.Now().UnixNano()),
			Name:      req.Name,
			Format:    req.Format,
			Status:    "completed",
			CreatedAt: time.Now(),
			TenantID:  tenantIDStr,
		}
		exportJobsV2Mu.Lock()
		exportJobsV2 = append(exportJobsV2, job)
		// (#702 R70) bounded retention (#560 cap-1000 canon, #489 evict-oldest
		// family): an authenticated tenant could previously grow the in-memory
		// job history (and the GET list response) without limit until restart.
		if len(exportJobsV2) > 1000 {
			exportJobsV2 = exportJobsV2[len(exportJobsV2)-1000:]
		}
		exportJobsV2Mu.Unlock()
		writeJSON(w, http.StatusCreated, job)

	case strings.HasSuffix(r.URL.Path, "/download") && r.Method == http.MethodGet:
		// Extract export ID from path: /api/v1/audit/exports/{id}/download
		pathParts := strings.Split(strings.TrimSuffix(r.URL.Path, "/download"), "/")
		exportID := pathParts[len(pathParts)-1]

		// SECURITY: verify the export job belongs to the caller's tenant.
		exportJobsV2Mu.RLock()
		var matchedJob *ExportJobV2
		for i := range exportJobsV2 {
			if exportJobsV2[i].ID == exportID {
				matchedJob = &exportJobsV2[i]
				break
			}
		}
		exportJobsV2Mu.RUnlock()

		if matchedJob == nil {
			writeJSONError(w, http.StatusNotFound, "export not found")
			return
		}
		if matchedJob.TenantID != tenantIDStr {
			writeJSONError(w, http.StatusForbidden, "access denied: export does not belong to your tenant")
			return
		}

		w.Header().Set("Content-Type", "application/octet-stream")
		// (#561 F4 R320) job.Name is client-supplied and used to ride
		// verbatim into the Content-Disposition value - parameter
		// confusion ("; filename*=...", quote tricks) for proxies and
		// browser filename parsing. Keep a conservative charset, cap
		// length, quote per RFC 6266.
		w.Header().Set("Content-Disposition", `attachment; filename="`+sanitizeExportFilename(matchedJob.Name)+`.csv"`)
		w.WriteHeader(http.StatusOK)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// sanitizeExportFilename (#561 F4 R320) keeps only a conservative
// filename charset, caps the length, and falls back to "export" when
// nothing survives - the raw client-supplied name used to reach the
// Content-Disposition header value verbatim.
func sanitizeExportFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		}
		if b.Len() >= 128 {
			break
		}
	}
	if b.Len() == 0 {
		return "export"
	}
	return b.String()
}
