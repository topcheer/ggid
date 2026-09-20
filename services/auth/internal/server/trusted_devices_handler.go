package server

import (
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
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
	// TenantID (#454 R242): admin arms need a tenant predicate; the real
	// service store is Redis keyed by tenant - this legacy surface embeds
	// tenant per entry. Legacy "" entries are platform-admin-only (#453).
	TenantID string `json:"tenant_id,omitempty"`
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
	// (#454 R242) hasAdminScope passes tenant:admin, but the admin arms are
	// not global: platform admins see all (incl legacy "" entries); tenant
	// admins are bounded to their own tenant (#453 pattern).
	isPlatformAdmin := hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin")
	tenantAdminBounded := isAdmin && !isPlatformAdmin
	callerTenant := ""
	if tenantAdminBounded {
		if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
			callerTenant = tc.TenantID.String()
		}
	}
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
			// (#459 R250) bounded read by caller class (was: full-table
			// scan feeding the Go-side filters below). The Go-side
			// user filter and the #454 R242 empty-tenant skip MUST stay:
			// ListJSONTenant's SQL deliberately keeps legacy ""-tenant rows
			// visible, and this arm hides them from tenant admins.
			var rows []map[string]any
			var derr error // (#956 R58) DB error must not fold into a fake-empty 200 (#949 canon)
			switch {
			case tenantAdminBounded && callerTenant != "":
				rows, derr = h.memMapRepo.ListJSONTenant(r.Context(), "auth_trusted_devices_json", callerTenant, 1000)
			case isAdmin:
				rows, derr = h.memMapRepo.ListJSONLimit(r.Context(), "auth_trusted_devices_json", 1000)
			default:
				rows, derr = h.memMapRepo.ListJSONByUser(r.Context(), "auth_trusted_devices_json", userID, 1000)
			}
			if derr != nil {
				writeError(w, http.StatusInternalServerError, "failed to load trusted devices")
				return
			}
			if len(rows) > 0 {
				var devices []map[string]any
				for _, row := range rows {
					uid, _ := row["user_id"].(string)
					if userID != "" && uid != userID {
						continue
					}
					if tenantAdminBounded {
						rowTenant, _ := row["tenant_id"].(string)
						if rowTenant == "" || rowTenant != callerTenant {
							continue
						}
					}
					devices = append(devices, row)
				}
				writeJSON(w, http.StatusOK, map[string]any{"trusted_devices": devices, "count": len(devices)})
				return
			}
		}
		trustedDeviceMu.RLock()
		var devices []*TrustedDevice
		for _, d := range trustedDevices {
			if userID != "" && d.UserID != userID {
				continue
			}
			if tenantAdminBounded && (d.TenantID == "" || d.TenantID != callerTenant) {
				continue
			}
			devices = append(devices, d)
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
		} else if tenantAdminBounded {
			// (#454 R242) tenant admins may only delete devices attributed
			// to their own tenant; platform admins bypass.
			entryTenant := ""
			trustedDeviceMu.RLock()
			if d, ok := trustedDevices[deviceID]; ok {
				entryTenant = d.TenantID
			}
			trustedDeviceMu.RUnlock()
			if entryTenant == "" && h.memMapRepo != nil {
				if row, err := h.memMapRepo.GetJSON(r.Context(), "auth_trusted_devices_json", deviceID); err == nil && row != nil {
					entryTenant, _ = row["tenant_id"].(string)
				}
			}
			if entryTenant == "" || entryTenant != callerTenant {
				writeError(w, http.StatusForbidden, "device belongs to another tenant")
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
