package server

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// handleImportAsync creates a new async import job.
// POST /api/v1/identity/users/import-async
//
// Supports multipart file upload or inline JSON body.
// Returns job_id immediately; processing runs asynchronously.
// importProcSem (#585 R29) bounds concurrent import-processing goroutines;
// capacity 4 keeps the shared pgx pool serviceable for normal traffic
// while allowing parallel tenant imports.
var importProcSem = make(chan struct{}, 4)

func (h *HTTPHandler) handleImportAsync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#115 R48) SECURITY: import-async/create is the same ungated alias
	// family as bulk-import - admin scope required in-service. Checked
	// before the repo-nil early return so the gate always applies.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if h.importJobRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []any{}, "count": 0})
		return
	}

	// Resolve tenant.
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	// Parse the uploaded file or inline JSON.
	var records []ImportUserRecord
	var format string

	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		// Multipart file upload.
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSONError(w, http.StatusBadRequest, "failed to parse multipart form")
			return
		}

		file, header, err := r.FormFile("file")
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "file field required")
			return
		}
		defer file.Close()

		format = detectFormat(header.Filename)
		data, err := io.ReadAll(file)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "failed to read file")
			return
		}

		records, err = parseRecords(data, format)
		if err != nil {
			// (#501 R289) filename said one thing, bytes say another:
			// retry once with the sniffed format before failing.
			if alt := sniffFormat(data); alt != format {
				if r2, e2 := parseRecords(data, alt); e2 == nil {
					records, format, err = r2, alt, nil
				}
			}
		}
		if err != nil {
			slog.Warn("import validation error", "error", err)
			writeJSONError(w, http.StatusBadRequest, "invalid import request")
			return
		}
	} else {
		// Inline JSON body.
		r.Body = http.MaxBytesReader(w, r.Body, 10<<20) // 10MB limit
		format = "json"
		if err := json.NewDecoder(r.Body).Decode(&records); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}

	if len(records) == 0 {
		writeJSONError(w, http.StatusBadRequest, "no records to import")
		return
	}

	// SECURITY: Cap records to prevent resource exhaustion DoS.
	const maxImportRecords = 10000
	if len(records) > maxImportRecords {
		writeJSONError(w, http.StatusBadRequest, "too many records: maximum 10000 per import")
		return
	}

	// Dry-run mode: validate only, no DB writes.
	if r.URL.Query().Get("dry_run") == "true" {
		report := validateRecords(records)
		writeJSON(w, http.StatusOK, report)
		return
	}

	// (#585 R29) Concurrency cap: each accepted import spawns a worker
	// goroutine holding DB writes for up to 30 minutes; without a cap,
	// N concurrent imports exhaust the shared pgx pool for every tenant.
	// Acquire BEFORE persisting the job so saturation is honest (429,
	// no orphan pending row); release after processing or on early fail.
	select {
	case importProcSem <- struct{}{}:
	default:
		writeJSONError(w, http.StatusTooManyRequests, "import processing capacity saturated; retry shortly")
		return
	}
	releaseImportSlot := func() { <-importProcSem }

	// Create the job.
	now := time.Now().UTC()
	job := &ImportJob{
		ID:        "imp-" + uuid.New().String(),
		TenantID:  tc.TenantID,
		Format:    format,
		Status:    "pending",
		Total:     len(records),
		CreatedAt: now,
	}

	if err := h.importJobRepo.Create(r.Context(), job); err != nil {
		releaseImportSlot()
		slog.Error("failed to create import job", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "failed to create import job")
		return
	}

	// Process asynchronously with a bounded timeout to prevent
	// runaway goroutines that hold DB connections indefinitely.
	go func() {
		// (#585) release runs AFTER the panic recover (which writes the
		// terminal job state over DB) - defer order: first registered,
		// last executed.
		defer releaseImportSlot()
		defer func() {
			if r := recover(); r != nil {
				slog.Error("ProcessImportRecords panic", "error", r, "job_id", job.ID)
				// (#358 R169) a panic used to strand the job at 'processing'
				// forever (recover only logged). Write a terminal state so
				// the job-status escape hatch works.
				h.markImportJobAborted(job.ID, fmt.Sprintf("internal panic (%v)", r))
			}
		}()
		// Allow up to 30 minutes for 10K records (~180ms/record).
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		h.ProcessImportRecords(ctx, job.ID, tc.TenantID, records)
	}()

	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id":  job.ID,
		"status":  "pending",
		"total":   job.Total,
		"format":  job.Format,
		"message": "import job created; poll GET /api/v1/identity/users/import-async/" + job.ID + " for status",
	})
}

// handleImportAsyncStatus returns the current status of an import job.
// GET /api/v1/identity/users/import-async/:job_id
func (h *HTTPHandler) handleImportAsyncStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY (#235 R94): the POST sibling requires an admin scope; this
	// status endpoint exposed the same data with no scope check at all.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	// SECURITY (#235 R94): tenant context validated BEFORE the nil-repo
	// early return so the fail-closed posture holds even in repo-less
	// (dev/skeleton) configurations.
	tc, terr := ggidtenant.FromContext(r.Context())
	if terr != nil || tc.TenantID == uuid.Nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}

	if h.importJobRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []any{}, "count": 0})
		return
	}

	jobID := strings.TrimPrefix(r.URL.Path, "/api/v1/identity/users/import-async/")
	// Remove any trailing slash or query.
	jobID = strings.TrimSuffix(jobID, "/")
	// (#647 R50) the console fetches /{id}/errors but this handler treated
	// the whole remainder as the jobID - constant 404 "job not found".
	wantErrors := false
	if strings.HasSuffix(jobID, "/errors") {
		wantErrors = true
		jobID = strings.TrimSuffix(jobID, "/errors")
	}
	if jobID == "" {
		writeJSONError(w, http.StatusBadRequest, "job_id required in path")
		return
	}

	job, err := h.importJobRepo.Get(r.Context(), jobID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "job not found")
		return
	}
	h.serveImportJob(w, tc, job, jobID, wantErrors)
}

// serveImportJob serves a fetched import job after the repo lookup.
// Extracted (#962 R60) so the ownership-vs-errors ordering is directly
// testable without a DB pool.
func (h *HTTPHandler) serveImportJob(w http.ResponseWriter, tc *ggidtenant.Context, job *ImportJob, jobID string, wantErrors bool) {
	// SECURITY (#962 R60): ownership comparison FIRST - the /errors branch
	// (#647 R50) used to serve job.Errors (row usernames = PII) before
	// this check, leaking failed-import identities cross-tenant to any
	// admin-scoped caller with a valid job id. Tenant context was already
	// validated fail-closed in the caller, before the nil-repo early
	// return.
	if job.TenantID != tc.TenantID {
		writeJSONError(w, http.StatusNotFound, "job not found")
		return
	}
	if wantErrors {
		// (#647 R50) the ImportJob already carries its row errors - serve
		// them honestly instead of 404-ing the console's error download.
		if job.Errors == nil {
			job.Errors = []ImportRowError{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"job_id": jobID, "errors": job.Errors, "count": len(job.Errors)})
		return
	}

	writeJSON(w, http.StatusOK, job)
}

// handleImportAsyncList lists all import jobs for the tenant.
// GET /api/v1/identity/users/import-async
func (h *HTTPHandler) handleImportAsyncList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if h.importJobRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []any{}, "count": 0})
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	jobs, err := h.importJobRepo.List(r.Context(), tc.TenantID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list jobs")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":  jobs,
		"count": len(jobs),
	})
}

// detectFormat infers the file format from the filename extension.
// (#501 R289) filenames are client-controlled; a JSON payload named .csv
// misroutes into the CSV parser. The caller falls back to sniffing the
// actual bytes when the suffix-derived parse fails.
func detectFormat(filename string) string {
	if strings.HasSuffix(strings.ToLower(filename), ".csv") {
		return "csv"
	}
	return "json"
}

// sniffFormat looks at the payload bytes: JSON imports are either a JSON
// array/object or our {"users": [...]} envelope; anything else with commas
// and newlines is treated as CSV by the parser anyway.
func sniffFormat(data []byte) string {
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		return "json"
	}
	return "csv"
}

// parseRecords parses user records from JSON or CSV data.
func parseRecords(data []byte, format string) ([]ImportUserRecord, error) {
	switch format {
	case "csv":
		return parseCSVRecords(data)
	default:
		return parseJSONRecords(data)
	}
}

func parseJSONRecords(data []byte) ([]ImportUserRecord, error) {
	var records []ImportUserRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, err
	}
	return records, nil
}

func parseCSVRecords(data []byte) ([]ImportUserRecord, error) {
	reader := csv.NewReader(strings.NewReader(string(data)))
	reader.FieldsPerRecord = -1 // Allow variable fields

	header, err := reader.Read()
	if err != nil {
		return nil, err
	}

	// Build column index map.
	colMap := make(map[string]int)
	for i, col := range header {
		colMap[strings.ToLower(strings.TrimSpace(col))] = i
	}

	var records []ImportUserRecord
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			continue
		}

		rec := ImportUserRecord{}
		if idx, ok := colMap["username"]; ok && idx < len(row) {
			rec.Username = row[idx]
		}
		if idx, ok := colMap["email"]; ok && idx < len(row) {
			rec.Email = row[idx]
		}
		if idx, ok := colMap["password"]; ok && idx < len(row) {
			rec.Password = row[idx]
		}
		if idx, ok := colMap["display_name"]; ok && idx < len(row) {
			rec.DisplayName = row[idx]
		}
		records = append(records, rec)
	}

	return records, nil
}

// ValidationReport is returned for dry-run import validation.
type ValidationReport struct {
	Total   int              `json:"total"`
	Valid   int              `json:"valid"`
	Invalid int              `json:"invalid"`
	Errors  []ImportRowError `json:"errors,omitempty"`
	Preview PreviewRows      `json:"preview"`
}

// PreviewRows contains sample valid rows for the frontend to display.
type PreviewRows struct {
	ValidRows []ImportUserRecord `json:"valid_rows"`
}

// validateRecords checks all records without writing to DB.
// Returns a report with counts, per-row errors, and 3 sample valid rows.
func validateRecords(records []ImportUserRecord) *ValidationReport {
	report := &ValidationReport{
		Total: len(records),
	}

	// Track seen usernames for duplicate detection.
	seenUsernames := make(map[string]bool)

	for i, rec := range records {
		rowNum := i + 1

		// Validate email format.
		if rec.Email == "" || !isValidEmail(rec.Email) {
			report.Invalid++
			report.Errors = append(report.Errors, ImportRowError{
				Row: rowNum, Username: rec.Username, Error: "invalid or missing email",
			})
			continue
		}

		// Validate username.
		if rec.Username == "" {
			report.Invalid++
			report.Errors = append(report.Errors, ImportRowError{
				Row: rowNum, Error: "missing username",
			})
			continue
		}

		// Check for duplicate username within this batch.
		if seenUsernames[rec.Username] {
			report.Invalid++
			report.Errors = append(report.Errors, ImportRowError{
				Row: rowNum, Username: rec.Username, Error: "duplicate username in batch",
			})
			continue
		}
		seenUsernames[rec.Username] = true

		// Validate password strength (min 8 chars).
		if len(rec.Password) < 8 || len(rec.Password) > 64 {
			report.Invalid++
			report.Errors = append(report.Errors, ImportRowError{
				Row: rowNum, Username: rec.Username, Error: "password too short (min 8 chars)",
			})
			continue
		}
		// (R500 sa-102①) display_name had no app-layer check while
		// username/password did: a >200-char CSV cell passed dry-run as
		// "valid" then failed at INSERT time on users.display_name
		// VARCHAR(200) with a generic DB error - the dry-run report lied.
		if len(rec.DisplayName) > 200 {
			report.Invalid++
			report.Errors = append(report.Errors, ImportRowError{
				Row: rowNum, Username: rec.Username, Error: "display name too long (max 200 chars)",
			})
			continue
		}
		rec.DisplayName = strings.TrimSpace(rec.DisplayName)

		// Row is valid.
		report.Valid++

		// Collect up to 3 sample valid rows for preview.
		if len(report.Preview.ValidRows) < 3 {
			report.Preview.ValidRows = append(report.Preview.ValidRows, rec)
		}
	}

	return report
}

// markImportJobAborted (#358 R169) writes a terminal state for an import
// job whose processing goroutine died (panic). Fresh short ctx - the work
// ctx may be expired or cancelled. Best-effort: guarded by its own recover
// because this runs inside a deferred handler, where a second panic would
// crash the process.
func (h *HTTPHandler) markImportJobAborted(jobID, reason string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("import abort-marker write panicked", "job_id", jobID, "error", r)
		}
	}()
	if h.importJobRepo == nil {
		return
	}
	fctx, fcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer fcancel()
	if err := h.importJobRepo.Complete(fctx, jobID, 0, 0, []ImportRowError{{
		Row: 0, Error: "job aborted: " + reason,
	}}); err != nil {
		slog.Error("failed to write import abort marker", "job_id", jobID, "error", err)
	}
}
