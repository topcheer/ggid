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
	evidenceMu sync.RWMutex
	// (#996 R71) tenant-bucketed: the flat id-keyed map made every GET an
	// O(all-tenants) scan under RLock and grew without bound; the bucket
	// shape scopes both the scan and the growth accounting to one tenant.
	evidenceStore = make(map[string]map[string]*ComplianceEvidence)
	// (#996 R71) GET clamp: the response body used to grow unbounded with
	// the tenant's collected evidence.
	maxEvidenceListResults = 500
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
	// (#996 R71) admin gate per the #826 R48 canon (tenantAdminScopeAny):
	// this face used to accept writes from ANY authenticated tenant member
	// - the in-memory compliance store is admin tooling, not self-service.
	// Evidence is tenant-scoped data, so tenant-level admins qualify
	// (platform/security/org admins too); plain members get 403.
	if !tenantAdminScopeAny(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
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
		bucket := evidenceStore[tenantID.String()]
		if bucket == nil {
			bucket = make(map[string]*ComplianceEvidence)
			evidenceStore[tenantID.String()] = bucket
		}
		bucket[ev.ID] = ev
		evidenceMu.Unlock()
		writeJSON(w, http.StatusCreated, ev)

	case http.MethodGet:
		framework := r.URL.Query().Get("framework")
		controlID := r.URL.Query().Get("control_id")
		// (#996 R71) iterate ONLY this tenant's bucket - the old flat-map
		// scan walked every tenant's entries under RLock (O(global N),
		// cross-tenant latency amplification + response unbounded).
		evidenceMu.RLock()
		bucket := evidenceStore[tenantID.String()]
		result := []*ComplianceEvidence{}
		for _, ev := range bucket {
			if framework != "" && ev.Framework != framework {
				continue
			}
			if controlID != "" && ev.ControlID != controlID {
				continue
			}
			result = append(result, ev)
		}
		evidenceMu.RUnlock()
		truncated := false
		if len(result) > maxEvidenceListResults {
			result = result[:maxEvidenceListResults]
			truncated = true
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"evidence":  result,
			"count":     len(result),
			"truncated": truncated,
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
