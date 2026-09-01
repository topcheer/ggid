package server

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

type TrustedDevice struct {
	DeviceID    string    `json:"device_id"`
	UserID      string    `json:"user_id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	TrustedAt   time.Time `json:"trusted_at"`
	SkipMFA     bool      `json:"skip_mfa"`
}

var (
	trustedDeviceMu sync.RWMutex
	trustedDevices  = make(map[string]*TrustedDevice)
)

// GET /api/v1/auth/devices/trusted?user_id=X
// DELETE /api/v1/auth/devices/trusted/{device_id}
func (h *Handler) handleTrustedDevices(w http.ResponseWriter, r *http.Request) {
	// (#182 R72) this handler lives in the user domain (no admin prefix
	// covers /api/v1/auth/devices/trusted). Non-admin callers may only see
	// and revoke their OWN devices - previously an omitted user_id listed
	// every user's devices across tenants (fingerprint + skip_mfa leak) and
	// DELETE removed ANY user's device with zero checks.
	callerID := r.Header.Get("X-User-ID")
	isAdmin := hasAdminScope(r)
	if r.Method == http.MethodGet {
		userID := r.URL.Query().Get("user_id")
		if !isAdmin {
			if callerID == "" {
				writeError(w, http.StatusBadRequest, "caller identity required")
				return
			}
			userID = callerID // force own view
		}
		// Try PG first, fall back to in-memory map
		if h.memMapRepo != nil {
			rows, _ := h.memMapRepo.ListJSON(r.Context(), "auth_trusted_devices_json")
			if len(rows) > 0 {
				var devices []map[string]any
				for _, row := range rows {
					uid, _ := row["user_id"].(string)
					if userID == "" || uid == userID {
						devices = append(devices, row)
					}
				}
				writeJSON(w, http.StatusOK, map[string]any{"trusted_devices": devices, "count": len(devices)})
				return
			}
		}
		trustedDeviceMu.RLock()
		var devices []*TrustedDevice
		for _, d := range trustedDevices {
			if userID == "" || d.UserID == userID {
				devices = append(devices, d)
			}
		}
		trustedDeviceMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"trusted_devices": devices, "count": len(devices)})
		return
	}

	if r.Method == http.MethodDelete {
		deviceID := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/devices/trusted/")
		if deviceID == "" || deviceID == "/api/v1/auth/devices/trusted" {
			writeError(w, http.StatusBadRequest, "device_id required")
			return
		}
		if !isAdmin {
			if callerID == "" {
				writeError(w, http.StatusBadRequest, "caller identity required")
				return
			}
			// (#182 R72) ownership read-back before delete (mem then PG).
			owner := ""
			trustedDeviceMu.RLock()
			if d, ok := trustedDevices[deviceID]; ok {
				owner = d.UserID
			}
			trustedDeviceMu.RUnlock()
			if owner == "" && h.memMapRepo != nil {
				if row, err := h.memMapRepo.GetJSON(r.Context(), "auth_trusted_devices_json", deviceID); err == nil && row != nil {
					if uid, ok := row["user_id"].(string); ok {
						owner = uid
					}
				}
			}
			if owner != "" && owner != callerID {
				writeError(w, http.StatusForbidden, "device belongs to another user")
				return
			}
		}
		trustedDeviceMu.Lock()
		delete(trustedDevices, deviceID)
		trustedDeviceMu.Unlock()
		// PG delete
		if h.memMapRepo != nil {
			if err := h.memMapRepo.DeleteJSON(r.Context(), "auth_trusted_devices_json", deviceID); err != nil {
				// (#182 R72) was discarded while answering status:revoked.
				writeError(w, http.StatusInternalServerError, "failed to revoke device trust")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "revoked", "device_id": deviceID, "message": "device trust removed — MFA required on next login"})
		return
	}

	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}
