package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// nhiRiskScanRequest is the DTO for triggering a manual risk scan.
type nhiRiskScanRequest struct {
	NHIID        string  `json:"nhi_id"`
	Endpoint     string  `json:"endpoint"`
	CallsPerHour float64 `json:"calls_per_hour"`
	IP           string  `json:"ip"`
	Hour         int     `json:"hour"` // 0-23, -1 = use current hour
}

func (h *HTTPHandler) handleNHIRisk(w http.ResponseWriter, r *http.Request) {
	// (#303 R124) the scan arm writes REAL PG state (SaveRiskScore +
	// SaveBaseline - the baseline feeds the anomaly engine scoring future
	// scans), so fabricating scores / poisoning baselines is admin-only.
	// The read arms share the gate for simplicity (viewer read-seed access
	// can be split later if the product wants it).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/identity/nhi")

	switch {
	case strings.HasPrefix(path, "/risk-alerts"):
		// (#894 R31) method checked before the per-NHI Contains fallback so
		// a wrong-method call on a literal route 405s instead of being
		// hijacked into the /<id>/risk arm's 400 INVALID_ID.
		if r.Method != http.MethodGet {
			errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
			return
		}
		h.nhiRiskAlerts(w, r)
	case strings.HasPrefix(path, "/risk/scan"):
		if r.Method != http.MethodPost {
			errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
			return
		}
		h.nhiRiskScan(w, r)
	case strings.Contains(path, "/risk") && r.Method == http.MethodGet:
		// GET /api/v1/identity/nhi/:id/risk (#894 R31: reachable via the
		// /nhi/ subtree delegation in handleNHIDecommission; previously this
		// arm was dead behind the mux and the documented route 405'd)
		h.nhiGetRisk(w, r, path)
	default:
		errors.WriteSimpleAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

// nhiGetRisk returns the risk score for a specific NHI.
// Path format: /<nhi_id>/risk
func (h *HTTPHandler) nhiGetRisk(w http.ResponseWriter, r *http.Request, path string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_PATH", "path format: /<nhi_id>/risk")
		return
	}

	nhiID, err := uuid.Parse(parts[0])
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_ID", "invalid NHI ID")
		return
	}

	if h.nhiRiskEngine == nil && h.nhiRiskPGRepo == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"nhi_id":  nhiID,
			"score":   0,
			"level":   "unknown",
			"message": "NHI risk engine not configured",
		})
		return
	}

	// Try PG first (persistent), fall back to in-memory.
	// (#307 R125) the PG read error is logged now: the previous silent
	// degradation made a store outage indistinguishable from "no data".
	// (#458 R247) the risk ledger is id-keyed with no tenant column - the
	// read is tenant-bound via the nhi_identities JOIN (fail-closed: no
	// tenant context = no data).
	tc, tcErr := ggidtenant.FromContext(r.Context())
	if tcErr != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "TENANT_REQUIRED", "tenant context required")
		return
	}
	if h.nhiRiskPGRepo != nil {
		score, err := h.nhiRiskPGRepo.GetRiskScore(r.Context(), tc.TenantID, nhiID)
		if err == nil && score != nil {
			writeJSON(w, http.StatusOK, score)
			return
		}
		if err != nil {
			slog.Warn("nhi risk score PG read failed - degrading to in-memory",
				"nhi_id", nhiID, "error", err)
		}
	}

	// (#458 R247) the in-memory engine is id-keyed with zero tenant
	// attribution - its fallback is platform-only; a tenant admin without
	// the persistent store gets the honest no-data view.
	if h.nhiRiskEngine != nil && sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		score := h.nhiRiskEngine.GetRiskScore(nhiID)
		if score == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"nhi_id":  nhiID,
				"score":   0,
				"level":   "unknown",
				"message": "no risk evaluation performed yet",
			})
			return
		}

		writeJSON(w, http.StatusOK, score)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"nhi_id":  nhiID,
		"score":   0,
		"level":   "unknown",
		"message": "no risk data available",
	})
}

// nhiRiskAlerts returns all high-risk NHIs.
func (h *HTTPHandler) nhiRiskAlerts(w http.ResponseWriter, r *http.Request) {
	threshold := 50 // high and above

	// (#458 R247) tenant-bound like the per-NHI read.
	// (#894 R31) no tenant context is now a 400 like every other arm in
	// the family (the per-NHI read 400s at the same precondition): the
	// previous 200+empty made an assembly fault indistinguishable from a
	// genuinely clean tenant for alert consumers.
	tc, tcErr := ggidtenant.FromContext(r.Context())
	if tcErr != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "TENANT_REQUIRED", "tenant context required")
		return
	}
	// Try PG first (persistent), fall back to in-memory.
	// (#307 R125) PG read errors are logged so a store outage is visible;
	// the in-memory fallback response carries source:memory explicitly
	// (the PG-success path already says source:postgres).
	if h.nhiRiskPGRepo != nil {
		alerts, err := h.nhiRiskPGRepo.ListHighRisk(r.Context(), tc.TenantID, threshold)
		if err == nil && alerts != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"alerts":    alerts,
				"count":     len(alerts),
				"threshold": threshold,
				"source":    "postgres",
			})
			return
		}
		if err != nil {
			slog.Warn("nhi risk alerts PG read failed - degrading to in-memory", "error", err)
		}
	}

	if h.nhiRiskEngine == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"alerts":    []*NHIRiskScore{},
			"count":     0,
			"threshold": threshold,
			"source":    "memory",
		})
		return
	}

	// (#458 R247) engine fallback is zero-attribution - platform-only;
	// tenant admins get the honest empty view above.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSON(w, http.StatusOK, map[string]any{
			"alerts":    []*NHIRiskScore{},
			"count":     0,
			"threshold": threshold,
			"source":    "memory",
		})
		return
	}
	alerts := h.nhiRiskEngine.ListHighRisk(threshold)
	if alerts == nil {
		alerts = []*NHIRiskScore{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"alerts":    alerts,
		"count":     len(alerts),
		"threshold": threshold,
		"source":    "memory",
	})
}

// nhiRiskScan triggers a manual risk evaluation for an NHI.
func (h *HTTPHandler) nhiRiskScan(w http.ResponseWriter, r *http.Request) {
	var req nhiRiskScanRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request body")
		return
	}
	if req.NHIID == "" {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "nhi_id is required")
		return
	}

	nhiID, err := uuid.Parse(req.NHIID)
	if err != nil {
		errors.WriteSimpleAPIError(w, http.StatusBadRequest, "INVALID_ID", "invalid NHI ID format")
		return
	}

	// (#458 R247 sa-135) WRITE binding: risk scores/baselines keyed by this
	// body nhi_id persist unbound - without an ownership check a tenant:admin
	// poisons another tenant's NHI risk (inflate or whitewash to 0), and the
	// tenant-bound reads JOIN the victim's identity so the poison reads back
	// to the victim's admin. Platform admin is the unbound semantic.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		tc, tcErr := ggidtenant.FromContext(r.Context())
		if tcErr != nil {
			errors.WriteSimpleAPIError(w, http.StatusBadRequest, "TENANT_REQUIRED", "tenant context required")
			return
		}
		if h.nhiPGRepo != nil {
			owned, oerr := h.nhiPGRepo.NHIExistsForTenant(r.Context(), req.NHIID, tc.TenantID)
			if oerr == nil && !owned {
				errors.WriteSimpleAPIError(w, http.StatusForbidden, "FORBIDDEN", "nhi belongs to another tenant")
				return
			}
			if oerr != nil {
				// store outage: fail closed for cross-tenant-sensitive writes
				errors.WriteSimpleAPIError(w, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "cannot verify nhi ownership")
				return
			}
		} else {
			// no identity store to verify against: zero-attribution engine
			// writes stay platform-only (fail closed)
			errors.WriteSimpleAPIError(w, http.StatusForbidden, "FORBIDDEN", "risk writes require platform scope without the identity store")
			return
		}
	}

	if h.nhiRiskEngine == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"nhi_id":  nhiID,
			"score":   0,
			"level":   "unknown",
			"message": "NHI risk engine not configured",
		})
		return
	}

	hour := req.Hour
	if hour < 0 || hour > 23 {
		hour = time.Now().Hour()
	}

	activity := CurrentActivity{
		NHIID:        req.NHIID,
		Endpoint:     req.Endpoint,
		CallsPerHour: req.CallsPerHour,
		IP:           req.IP,
		Hour:         hour,
	}

	score := h.nhiRiskEngine.EvaluateRisk(nhiID, activity)

	// Persist to PostgreSQL for survival across restarts.
	// (#307 R125) the previous discards (_ =) returned 200 with the score
	// as-if-persisted while a PG failure meant the next read (after the
	// in-memory copy is gone) shows nothing - fabricated persistence on the
	// write path. Errors are now surfaced as persisted:false + a warning.
	persisted := false
	if h.nhiRiskPGRepo != nil {
		if err := h.nhiRiskPGRepo.SaveRiskScore(r.Context(), score); err != nil {
			slog.Warn("nhi risk score persist failed",
				"nhi_id", req.NHIID, "error", err)
		} else {
			persisted = true
		}
		// Persist baseline update.
		if err := h.nhiRiskPGRepo.SaveBaseline(r.Context(), &NHIBehaviorBaseline{
			NHIID:           req.NHIID,
			Endpoint:        req.Endpoint,
			AvgCallsPerHour: req.CallsPerHour,
			LastSeen:        time.Now(),
		}); err != nil {
			slog.Warn("nhi baseline persist failed (anomaly engine drift risk)",
				"nhi_id", req.NHIID, "error", err)
		}
	}
	if score.Signals == nil {
		score.Signals = map[string]any{}
	}
	score.Signals["persisted"] = persisted

	// High-risk note (#299 R122): the previous block fabricated
	// soar_triggered=true + "token_revoke + admin_notify" while NO revoke or
	// notify existed repo-wide - ops reading the signal would skip manual
	// incident response on a live high-risk NHI. Honest signal now: the
	// automated response is explicitly NOT implemented and must be flagged
	// so a human acts.
	if score.Score >= 70 {
		score.Signals["soar_triggered"] = false
		score.Signals["soar_note"] = "automated response not implemented: manual review required"
		slog.Warn("NHI high-risk score: automated SOAR response NOT implemented - manual review required",
			"nhi_id", req.NHIID, "endpoint", req.Endpoint, "score", score.Score)
	}

	writeJSON(w, http.StatusOK, score)
}
