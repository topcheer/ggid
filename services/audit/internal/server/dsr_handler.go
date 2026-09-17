package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

type DSRRequest struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"` // access, deletion|erasure, portability, rectification, restriction, objection (#633)
	UserID    string    `json:"user_id"`
	Status    string    `json:"status"` // pending, processing, completed, rejected
	DueDate   time.Time `json:"due_date"`
	CreatedAt time.Time `json:"created_at"`
}

var (
	dsrMu       sync.RWMutex
	dsrRequests = make(map[string]*DSRRequest)
)

// POST/GET /api/v1/audit/dsr
//
// (#149 R60) GDPR data-subject requests were kept ONLY in the in-memory
// map: restart wiped every Art.15-20 request and 3 helm replicas held
// disjoint sets. The pool-backed paths below use the TYPED columns; the
// map remains only as the pool==nil dev fallback.
//
// (#846 R56) converged on the 018_data_governance shape (id UUID PK,
// user_id UUID): migration 024's id-TEXT block is IF NOT EXISTS and lands
// after 018 in the numeric order, so on the main deployment track the
// table has ALWAYS been 018-shaped - the old "dsr-" prefixed TEXT ids
// 22P02'd on every INSERT (GDPR create path dead). 018 is the single
// schema truth; the EnsureSchema mirrors (memory_map_repo2 here, identity
// data_gov_repo) are aligned but non-authoritative.
func (s *HTTPServer) handleDSR(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Type   string `json:"type"`
			UserID string `json:"user_id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		// (#626 R43) DSR type is a closed regulatory set (GDPR Art.15-21);
		// free text was persisted into the typed column verbatim.
		// (#633 R46) "erasure" is the console's spelling of deletion
		// (profile/privacy erase-my-data flow) - closing the enum without
		// it broke every erase click with a 400.
		switch req.Type {
		case "access", "deletion", "erasure", "portability", "rectification", "restriction", "objection":
		default:
			writeJSONError(w, http.StatusBadRequest, "type must be one of access, deletion, erasure, portability, rectification, restriction, objection")
			return
		}
		if req.UserID == "" {
			writeJSONError(w, http.StatusBadRequest, "user_id required")
			return
		}
		// (#846 R56) dsr_requests.user_id is a UUID column in the 018 shape;
		// free text would 22P02 at INSERT. Validate the contract up front.
		if _, err := uuid.Parse(req.UserID); err != nil {
			writeJSONError(w, http.StatusBadRequest, "user_id must be a UUID")
			return
		}
		now := time.Now().UTC()
		// (#846 R56) id column is UUID PK (018 shape) - "dsr-"-prefixed TEXT
		// ids can never persist on the main deployment track.
		dsr := &DSRRequest{ID: uuid.New().String(), Type: req.Type, UserID: req.UserID, Status: "pending", DueDate: now.Add(30 * 24 * time.Hour), CreatedAt: now}
		if s.pool != nil {
			tenantID, ok := resolveValidatedTenant(w, r)
			if !ok {
				return
			}
			// DueDate has no dedicated column (018 shape); the GDPR 30-day SLA
			// rides in the details JSONB.
			details, _ := json.Marshal(map[string]any{"due_date": dsr.DueDate})
			if err := s.pool.QueryRow(r.Context(),
				`INSERT INTO dsr_requests (id, tenant_id, user_id, request_type, status, details)
				 VALUES ($1, $2, $3, $4, $5, $6)
				 RETURNING created_at`,
				dsr.ID, tenantID, dsr.UserID, dsr.Type, dsr.Status, details,
			).Scan(&dsr.CreatedAt); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist DSR request")
				return
			}
		} else {
			dsrMu.Lock()
			dsrRequests[dsr.ID] = dsr
			dsrMu.Unlock()
		}
		writeJSON(w, http.StatusCreated, dsr)
	case http.MethodGet:
		if s.pool != nil {
			tenantID, ok := resolveValidatedTenant(w, r)
			if !ok {
				return
			}
			rows, err := s.pool.Query(r.Context(),
				`SELECT id, user_id, request_type, status,
				        details->>'due_date', created_at
				 FROM dsr_requests
				 WHERE tenant_id = $1
				 ORDER BY created_at DESC
				 LIMIT 500`, tenantID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to list DSR requests")
				return
			}
			defer rows.Close()
			result := make([]*DSRRequest, 0, 64)
			for rows.Next() {
				var d DSRRequest
				var dueDate *string
				if err := rows.Scan(&d.ID, &d.UserID, &d.Type, &d.Status, &dueDate, &d.CreatedAt); err != nil {
					// (#587 R29) a dropped row silently under-reports DSR
					// compliance counts - fail the list instead.
					writeJSONError(w, http.StatusInternalServerError, "failed to read DSR requests")
					return
				}
				if dueDate != nil {
					if t, err := time.Parse(time.RFC3339, *dueDate); err == nil {
						d.DueDate = t
					}
				}
				result = append(result, &d)
			}
			if err := rows.Err(); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to read DSR requests")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"dsr_requests": result, "count": len(result)})
			return
		}
		dsrMu.RLock()
		result := make([]*DSRRequest, 0, len(dsrRequests))
		for _, d := range dsrRequests {
			result = append(result, d)
		}
		dsrMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"dsr_requests": result, "count": len(result)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
