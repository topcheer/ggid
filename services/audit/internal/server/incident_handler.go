package httpserver

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	stderrors "errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SecurityIncident tracks a security incident.
type SecurityIncident struct {
	ID              string     `json:"id"`
	TenantID        string     `json:"tenant_id"`
	Severity        string     `json:"severity"`
	Type            string     `json:"type"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	AffectedUsers   []string   `json:"affected_users"`
	Status          string     `json:"status"`
	ResolutionNotes string     `json:"resolution_notes,omitempty"`
	AssignedTo      string     `json:"assigned_to,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	ResolvedAt      *time.Time `json:"resolved_at,omitempty"`
}

func incidentToMap(inc *SecurityIncident) map[string]any {
	m := map[string]any{
		"id":               inc.ID,
		"tenant_id":        inc.TenantID,
		"severity":         inc.Severity,
		"type":             inc.Type,
		"title":            inc.Title,
		"description":      inc.Description,
		"affected_users":   inc.AffectedUsers,
		"status":           inc.Status,
		"resolution_notes": inc.ResolutionNotes,
		"assigned_to":      inc.AssignedTo,
		// (#119 R50) resolved_at/created_at were omitted here, so ResolvedAt
		// (and even CreatedAt) were silently dropped on every persistence.
		"created_at": inc.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
	if inc.ResolvedAt != nil {
		m["resolved_at"] = inc.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	return m
}

func mapToIncident(row map[string]any) *SecurityIncident {
	inc := &SecurityIncident{}
	inc.ID = amGetString(row, "id")
	inc.TenantID = amGetString(row, "tenant_id")
	inc.Severity = amGetString(row, "severity")
	inc.Type = amGetString(row, "type")
	inc.Title = amGetString(row, "title")
	inc.Description = amGetString(row, "description")
	inc.Status = amGetString(row, "status")
	inc.ResolutionNotes = amGetString(row, "resolution_notes")
	inc.AssignedTo = amGetString(row, "assigned_to")
	// (#119 R50) read the persisted timestamps back (were one-way drops).
	if v := amGetString(row, "created_at"); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			inc.CreatedAt = t
		}
	}
	if v := amGetString(row, "resolved_at"); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			inc.ResolvedAt = &t
		}
	}
	if raw, ok := row["affected_users"].([]any); ok {
		for _, a := range raw {
			if s, ok := a.(string); ok {
				inc.AffectedUsers = append(inc.AffectedUsers, s)
			}
		}
	}
	return inc
}

// incidentListFromDB reads all incidents from the audit_incidents table.
// (#169 R68) returns an error instead of nil-on-failure: the old nil
// conflated 'DB down' with 'zero rows', and mid-iteration aborts returned a
// PARTIAL list as complete. Callers fall back to memMap only on (nil, nil).
func (s *HTTPServer) incidentListFromDB(r *http.Request, tenantID string) ([]*SecurityIncident, error) {
	if s.pool == nil {
		return nil, nil
	}
	// (#116 R49) bound the result set: the old unbounded query loaded EVERY
	// incident the tenant ever created per request (O(table) rows, each with
	// a full json.Unmarshal - trivially DoS-able by a tenant creating
	// incidents). Default 200, max 1000, ?limit=/?offset= paging.
	limit := 200
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 1000 {
		limit = v
	}
	offset := 0
	if v, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && v > 0 {
		offset = v
	}
	if offset < 0 || offset > 100000 {
		// (#583 R28 sa-54) identity-family precedent: clamp, never raw.
		offset = 100000
	}
	rows, err := s.pool.Query(r.Context(),
		`SELECT data::text FROM audit_incidents WHERE data->>'tenant_id' = $1
		 ORDER BY created_at DESC LIMIT $2 OFFSET $3`, tenantID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*SecurityIncident
	for rows.Next() {
		var dataJSON string
		if err := rows.Scan(&dataJSON); err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(dataJSON), &m) == nil {
			result = append(result, mapToIncident(m))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err // (#169 R68) partial list is not a complete answer
	}
	return result, nil
}

// incidentGetFromDB reads a single incident from DB.
// (#469 R262) error split: pgx.ErrNoRows flows to the mem-map fallback /
// 404 as before, but real store errors (and corrupt rows) now surface as
// errors instead of masquerading as 404 (#465-E convention).
func (s *HTTPServer) incidentGetFromDB(r *http.Request, id string) (*SecurityIncident, error) {
	if s.pool == nil {
		return nil, nil
	}
	var dataJSON string
	err := s.pool.QueryRow(r.Context(), `SELECT data::text FROM audit_incidents WHERE id = $1`, id).Scan(&dataJSON)
	if err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var m map[string]any
	if json.Unmarshal([]byte(dataJSON), &m) != nil {
		return nil, errJSONCorrupt
	}
	return mapToIncident(m), nil
}

// errJSONCorrupt marks a stored incident row that fails to decode (#469).
var errJSONCorrupt = stderrors.New("incident row corrupt")

// incidentResolveDB persists a resolution with a compare-and-set on the
// current status: the upsert only fires when the stored row is still open,
// so a concurrent resolve loses cleanly instead of overwriting the winner.
func (s *HTTPServer) incidentResolveDB(r *http.Request, inc *SecurityIncident) (bool, error) {
	if s.pool == nil {
		return false, nil
	}
	dataBytes, _ := json.Marshal(incidentToMap(inc))
	ct, err := s.pool.Exec(r.Context(),
		`INSERT INTO audit_incidents (id, data) VALUES ($1, $2)
		 ON CONFLICT (id) DO UPDATE SET data = $2
		 WHERE audit_incidents.data->>'status' = 'open'`,
		inc.ID, dataBytes)
	if err != nil {
		return false, err
	}
	return ct.RowsAffected() == 1, nil
}

// incidentSaveDB writes an incident to the audit_incidents table.
func (s *HTTPServer) incidentSaveDB(r *http.Request, inc *SecurityIncident) bool {
	if s.pool == nil {
		return false
	}
	dataBytes, _ := json.Marshal(incidentToMap(inc))
	_, err := s.pool.Exec(r.Context(),
		`INSERT INTO audit_incidents (id, data) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET data = $2`,
		inc.ID, dataBytes)
	return err == nil
}

// POST /api/v1/audit/incidents — create incident
// GET /api/v1/audit/incidents/active — list active incidents
// POST /api/v1/audit/incidents/{id}/resolve — resolve incident
func (s *HTTPServer) handleIncidents(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/audit/incidents")

	// SECURITY (R18 P1): tenant from verified header for all incident ops.
	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	tenantIDStr := tenantID.String()

	if path == "" || path == "/" {
		switch r.Method {
		case http.MethodPost:
			var req struct {
				TenantID      string   `json:"tenant_id"`
				Severity      string   `json:"severity"`
				Type          string   `json:"type"`
				Title         string   `json:"title"`
				Description   string   `json:"description"`
				AffectedUsers []string `json:"affected_users"`
				AssignedTo    string   `json:"assigned_to"`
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
			// (#119 R50) field caps: unbounded rows (multi-MB affected_users
			// or description) were amplified by the list endpoint decoding
			// every row whole - 200 x ~1MB per request.
			if len(req.Title) > 255 {
				writeJSONError(w, http.StatusBadRequest, "title too long (max 255)")
				return
			}
			if len(req.Description) > 10<<10 {
				writeJSONError(w, http.StatusBadRequest, "description too long (max 10KB)")
				return
			}
			if len(req.AssignedTo) > 255 {
				writeJSONError(w, http.StatusBadRequest, "assigned_to too long (max 255)")
				return
			}
			if len(req.AffectedUsers) > 100 {
				writeJSONError(w, http.StatusBadRequest, "affected_users too many (max 100)")
				return
			}
			for _, u := range req.AffectedUsers {
				if len(u) > 255 {
					writeJSONError(w, http.StatusBadRequest, "affected user entry too long (max 255)")
					return
				}
			}
			if req.Severity == "" {
				req.Severity = "medium"
			}
			switch req.Severity {
			case "low", "medium", "high", "critical":
			default:
				writeJSONError(w, http.StatusBadRequest, "severity must be low/medium/high/critical")
				return
			}
			if req.Type == "" {
				req.Type = "anomaly"
			}
			// (#552 C7 R318) Type used to persist any non-empty string while
			// the sibling Severity field above has an allowlist - arbitrary
			// type strings corrupt incident classification. "other" is the
			// escape hatch so exotic-but-legitimate classifications keep a
			// valid home instead of being rejected.
			switch req.Type {
			case "anomaly", "phishing", "malware", "unauthorized_access", "data_leak", "policy_violation", "account_compromise", "other":
			default:
				writeJSONError(w, http.StatusBadRequest, "type must be anomaly/phishing/malware/unauthorized_access/data_leak/policy_violation/account_compromise/other")
				return
			}
			inc := &SecurityIncident{
				ID: uuid.New().String(), TenantID: tenantIDStr,
				Severity: req.Severity, Type: req.Type, Title: req.Title,
				Description: req.Description, AffectedUsers: req.AffectedUsers,
				Status: "open", AssignedTo: req.AssignedTo, CreatedAt: time.Now().UTC(),
			}
			// Save to DB (primary) + memMapRepo (fallback cache).
			// (#119 R50) the DB result was ignored - a failed write still
			// left a memory-only row that GET's fallback served as durable.
			if s.pool != nil && !s.incidentSaveDB(r, inc) {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist incident")
				return
			}
			if s.memMapRepo2 != nil {
				s.memMapRepo2.StoreJSON(r.Context(), "audit_incidents", inc.ID, incidentToMap(inc))
			}
			writeJSON(w, http.StatusCreated, inc)
		case http.MethodGet:
			// Try DB first
			result, dbErr := s.incidentListFromDB(r, tenantIDStr)
			if dbErr != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to list incidents") // (#169 R68)
				return
			}
			if result == nil && s.memMapRepo2 != nil {
				// Fallback to memMapRepo — SECURITY: filter by tenant.
				rows, ferr := s.memMapRepo2.ListJSONTenant(r.Context(), "audit_incidents", tenantIDStr, 1000) // (#166 R67)
				if ferr != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to list incidents") // (#169 R68)
					return
				}
				for _, row := range rows {
					if amGetString(row, "tenant_id") == tenantIDStr {
						result = append(result, mapToIncident(row))
					}
				}
			}
			if result == nil {
				result = []*SecurityIncident{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"incidents": result, "count": len(result)})
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 2 && parts[1] == "resolve" {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			ResolutionNotes string `json:"resolution_notes"`
			ResolvedBy      string `json:"resolved_by"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#715 R74 sa-39 P2-1) resolve half missed the #119 R50 create-side
		// caps - notes/by ride whole into audit_incidents and the list
		// endpoint decodes every row (200 x ~1MB amplification).
		if len(req.ResolutionNotes) > 10<<10 {
			writeJSONError(w, http.StatusBadRequest, "resolution_notes too long (max 10KB)")
			return
		}
		if len(req.ResolvedBy) > 255 {
			writeJSONError(w, http.StatusBadRequest, "resolved_by too long (max 255)")
			return
		}

		// (#534 A1 R309) parse gate mirroring the handleEventByID canon -
		// malformed ids must answer 400, not 500 after a DB round-trip.
		if _, err := uuid.Parse(parts[0]); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid incident ID")
			return
		}
		// Try DB first, then memMapRepo
		inc, dbErr := s.incidentGetFromDB(r, parts[0])
		if dbErr != nil {
			// (#469 R262) store outage/corrupt row is not a 404.
			writeJSONError(w, http.StatusInternalServerError, "incident store unavailable")
			return
		}
		if inc == nil && s.memMapRepo2 != nil {
			rows, err := s.memMapRepo2.ListJSONTenant(r.Context(), "audit_incidents", tenantIDStr, 1000)
			if err != nil {
				// (#621 R42) error was dropped: DB fault fabricated an empty 200
				// incidents list.
				writeJSONError(w, http.StatusInternalServerError, "failed to load incidents")
				return
			}
			for _, row := range rows {
				if amGetString(row, "id") == parts[0] {
					inc = mapToIncident(row)
					break
				}
			}
		}
		if inc == nil {
			writeJSONError(w, http.StatusNotFound, "incident not found")
			return
		}
		// SECURITY: tenant ownership check — deny cross-tenant resolution.
		if inc.TenantID != tenantIDStr {
			writeJSONError(w, http.StatusForbidden, "cross-tenant incident access denied")
			return
		}
		// (#119 R50) CAS guard: the resolve was an unguarded read-modify-
		// write with a blind whole-row upsert - two concurrent resolves
		// silently lost the first one's notes (last-writer-wins).
		if inc.Status != "open" {
			writeJSONError(w, http.StatusConflict, "incident already resolved")
			return
		}
		now := time.Now().UTC()
		inc.Status = "resolved"
		inc.ResolutionNotes = req.ResolutionNotes
		inc.ResolvedAt = &now
		if s.pool != nil {
			// (#119 R50) distinguish a lost CAS race (409) from a real DB
			// error (500) - both were conflated into 409 before.
			ok, err := s.incidentResolveDB(r, inc)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist resolution")
				return
			}
			if !ok {
				writeJSONError(w, http.StatusConflict, "incident state changed, retry")
				return
			}
		}
		if s.memMapRepo2 != nil {
			s.memMapRepo2.StoreJSON(r.Context(), "audit_incidents", inc.ID, incidentToMap(inc))
		}
		writeJSON(w, http.StatusOK, inc)
		return
	}
	if len(parts) == 2 && parts[1] == "timeline" {
		s.handleIncidentTimeline(w, r)
		return
	}
	writeJSONError(w, http.StatusNotFound, "not found")
}

func (s *HTTPServer) handleIncidentsActive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// SECURITY (R18 P1): tenant from verified header.
	tid, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	tenantID := tid.String()

	// Try DB first
	all, dbErr := s.incidentListFromDB(r, tenantID)
	if dbErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list incidents") // (#169 R68)
		return
	}
	if all == nil && s.memMapRepo2 != nil {
		rows, ferr := s.memMapRepo2.ListJSONTenant(r.Context(), "audit_incidents", tenantID, 1000) // (#166 R67)
		if ferr != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to list incidents") // (#169 R68)
			return
		}
		for _, row := range rows {
			all = append(all, mapToIncident(row))
		}
	}

	result := []*SecurityIncident{}
	for _, inc := range all {
		if inc.Status != "open" && inc.Status != "investigating" {
			continue
		}
		if tenantID != "" && inc.TenantID != tenantID {
			continue
		}
		result = append(result, inc)
	}
	writeJSON(w, http.StatusOK, map[string]any{"incidents": result, "count": len(result)})
}
