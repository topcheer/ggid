package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
)

// ComplianceEvidence tracks collected evidence for a compliance framework.
type ComplianceEvidence struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"` // (#152 R61) stamped from the validated caller
	Framework   string    `json:"framework"` // soc2, hipaa, gdpr, iso27001
	ControlID   string    `json:"control_id"`
	Status      string    `json:"status"` // compliant, non_compliant, in_progress
	Artifacts   []string  `json:"artifacts"`
	Notes       string    `json:"notes,omitempty"`
	CollectedAt time.Time `json:"collected_at"`
	CollectedBy string    `json:"collected_by,omitempty"`
}

var (
	evidenceMu    sync.RWMutex
	evidenceStore = make(map[string]*ComplianceEvidence)
)

// (#152 R61) input bounds for evidence collection.
const (
	maxEvidenceNotesLen    = 8000
	maxEvidenceControlLen  = 128
	maxEvidenceCollectedBy = 128
	maxEvidenceArtifactCnt = 100
	maxEvidenceArtifactLen = 512
)

var validEvidenceStatuses = map[string]bool{
	"compliant": true, "non_compliant": true, "in_progress": true,
}

// POST /api/v1/audit/compliance/evidence — collect evidence.
// GET /api/v1/audit/compliance/evidence?framework=soc2 — query evidence.
func (s *HTTPServer) handleComplianceEvidence(w http.ResponseWriter, r *http.Request) {
	// (#152 R61) Evidence used to have NO tenant dimension: any tenant's
	// POST landed in a global map and every tenant's GET iterated ALL
	// entries (cross-tenant read of notes/collected_by). Validate the
	// caller up front and stamp + filter by tenant.
	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Framework   string   `json:"framework"`
			ControlID   string   `json:"control_id"`
			Status      string   `json:"status"`
			Artifacts   []string `json:"artifacts"`
			Notes       string   `json:"notes"`
			CollectedBy string   `json:"collected_by"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Framework == "" || req.ControlID == "" {
			writeJSONError(w, http.StatusBadRequest, "framework and control_id are required")
			return
		}
		// (#152 R61) bounds + enums
		if len(req.Framework) > maxEvidenceControlLen || len(req.ControlID) > maxEvidenceControlLen {
			writeJSONError(w, http.StatusBadRequest, "framework/control_id too long")
			return
		}
		if len(req.Notes) > maxEvidenceNotesLen || len(req.CollectedBy) > maxEvidenceCollectedBy {
			writeJSONError(w, http.StatusBadRequest, "notes/collected_by too long")
			return
		}
		if len(req.Artifacts) > maxEvidenceArtifactCnt {
			writeJSONError(w, http.StatusBadRequest, "too many artifacts")
			return
		}
		for _, a := range req.Artifacts {
			if len(a) > maxEvidenceArtifactLen {
				writeJSONError(w, http.StatusBadRequest, "artifact reference too long")
				return
			}
		}
		if req.Status == "" {
			req.Status = "compliant"
		}
		if !validEvidenceStatuses[req.Status] {
			writeJSONError(w, http.StatusBadRequest, "status must be compliant, non_compliant or in_progress")
			return
		}
		ev := &ComplianceEvidence{
			ID:          uuid.New().String(),
			TenantID:    tenantID.String(),
			Framework:   req.Framework,
			ControlID:   req.ControlID,
			Status:      req.Status,
			Artifacts:   req.Artifacts,
			Notes:       req.Notes,
			CollectedAt: time.Now().UTC(),
			CollectedBy: req.CollectedBy,
		}
		evidenceMu.Lock()
		evidenceStore[ev.ID] = ev
		evidenceMu.Unlock()
		writeJSON(w, http.StatusCreated, ev)

	case http.MethodGet:
		framework := r.URL.Query().Get("framework")
		controlID := r.URL.Query().Get("control_id")
		evidenceMu.RLock()
		result := []*ComplianceEvidence{}
		for _, ev := range evidenceStore {
			// (#152 R61) tenant-scoped reads only
			if ev.TenantID != tenantID.String() {
				continue
			}
			if framework != "" && ev.Framework != framework {
				continue
			}
			if controlID != "" && ev.ControlID != controlID {
				continue
			}
			result = append(result, ev)
		}
		evidenceMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"evidence": result,
			"count":    len(result),
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
