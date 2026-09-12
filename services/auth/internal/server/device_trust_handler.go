package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type DeviceTrust struct {
	DeviceID    string    `json:"device_id"`
	Managed     bool      `json:"managed"`
	Encrypted   bool      `json:"encrypted"`
	CompliantOS bool      `json:"compliant_os"`
	Jailbreak   bool      `json:"jailbreak"`
	LastSeen    time.Time `json:"last_seen"`
	TrustScore  int       `json:"trust_score"`
}

func (h *Handler) handleDeviceTrustScore(w http.ResponseWriter, r *http.Request) {
	// (#415 R214 + #458 R246) trust reporting/lookup is an MDM/management-
	// plane surface: the store has no user/tenant linkage AT ALL, so any
	// tenant admin could previously read or OVERWRITE (whitewash
	// trust_score) any device's posture record cross-tenant; platform-
	// only (#454 family, sharpest of the batch).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	deviceID := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/devices/")
	deviceID = strings.TrimSuffix(deviceID, "/trust-score")
	// (#534 B4 R310) device ids are free-form string keys - but an empty id
	// is malformed (400) and an UNKNOWN id must not answer a fabricated
	// all-zeros trust record (the #53 echo family): 404 instead.
	if deviceID == "" {
		writeError(w, http.StatusBadRequest, "device id is required")
		return
	}
	// Try PG first.
	if h.memMapRepo != nil {
		// (#458 R248 perf) the read pulled EVERY row (ListJSON full scan,
		// no WHERE/LIMIT) then matched device_id in Go - the table is
		// keyed BY device id (StoreDeviceTrust), so a direct GetJSON is
		// O(1) and the unbounded-scan amplification disappears.
		if row, _ := h.memMapRepo.GetJSON(r.Context(), "auth_device_trusts", deviceID); row != nil {
			writeJSON(w, http.StatusOK, row)
			return
		}
	}
	// (#534 B4 R310) unknown device: honest 404, was a fabricated 200
	// default ({trust_score:0, managed:false,...}).
	writeError(w, http.StatusNotFound, "device not found")
}

func (h *Handler) handleDeviceReport(w http.ResponseWriter, r *http.Request) {
	// (#415 R214 + #458 R246) same platform-only gate as the trust-score
	// arm above (zero-ownership store).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	deviceID := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/devices/")
	deviceID = strings.TrimSuffix(deviceID, "/report")
	// (#534 B4 R310) symmetric malformed-path gate.
	if deviceID == "" {
		writeError(w, http.StatusBadRequest, "device id is required")
		return
	}
	var req struct {
		Managed     bool `json:"managed"`
		Encrypted   bool `json:"encrypted"`
		CompliantOS bool `json:"compliant_os"`
		Jailbreak   bool `json:"jailbreak"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	score := 0
	if req.Managed {
		score += 30
	}
	if req.Encrypted {
		score += 25
	}
	if req.CompliantOS {
		score += 25
	}
	if !req.Jailbreak {
		score += 20
	}
	dt := &DeviceTrust{
		DeviceID: deviceID, Managed: req.Managed, Encrypted: req.Encrypted,
		CompliantOS: req.CompliantOS, Jailbreak: req.Jailbreak,
		LastSeen: time.Now().UTC(), TrustScore: score,
	}
	if h.memMapRepo != nil {
		h.memMapRepo.StoreDeviceTrust(r.Context(), map[string]any{
			"id": deviceID, "device_id": deviceID,
			"managed": dt.Managed, "encrypted": dt.Encrypted,
			"compliant_os": dt.CompliantOS, "jailbreak": dt.Jailbreak,
			"trust_score": dt.TrustScore,
		})
	}
	writeJSON(w, http.StatusOK, dt)
}
