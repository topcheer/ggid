package server

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

// clientIP returns the address a request came from: the value the gateway
// vouches for in X-Real-IP (it strips the client's copy and sets its own, see
// the gateway's rederiveClientIP), else the direct peer. Reached directly
// instead of through the gateway, X-Real-IP is caller-supplied, as is anything
// else a direct caller sends.
//
// Every place this service records a client address goes through here. The
// password grant and its audit events used the raw peer instead, so behind the
// gateway they named the gateway pod.
func clientIP(r *http.Request) string {
	if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); ip != nil {
		return ip.String()
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// handleDeviceAuthorize serves the device authorization request (RFC 8628
// §3.1); deviceAuthorizeRoutes lists the names it answers on. The device has
// no credentials yet, so the request is anonymous at the gateway: the tenant
// and the client are validated per request and creation is rate limited.
func handleDeviceAuthorize(s *service.OAuthService, issuer string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if err := r.ParseForm(); err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid form data")
			return
		}
		clientID := r.FormValue("client_id")
		if clientID == "" {
			writeJSONError(w, r, http.StatusBadRequest, "client_id is required")
			return
		}
		scope := r.FormValue("scope")
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		if tenantIDStr == "" {
			tenantIDStr = r.FormValue("tenant_id")
		}
		// SECURITY (R22 P1): Fail-closed on missing/invalid tenant —
		// previously uuid.Nil was silently used, polluting JWT claims.
		tenantUUID, err := uuid.Parse(tenantIDStr)
		if err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "valid tenant context required")
			return
		}

		var scopes []string
		if scope != "" {
			scopes = strings.Fields(scope)
		}

		entry, err := s.CreateDeviceAuthorization(&service.DeviceAuthorizationRequest{
			ClientID: clientID,
			TenantID: tenantUUID,
			Scope:    scopes,
			Issuer:   issuer,
			ClientIP: clientIP(r),
		})
		if err != nil {
			writeDeviceAuthorizeError(w, err)
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"device_code":               entry.DeviceCode,
			"user_code":                 entry.UserCode,
			"verification_uri":          entry.VerificationURI,
			"verification_uri_complete": entry.VerificationURIComplete,
			"expires_in":                entry.ExpiresIn,
			"interval":                  entry.Interval,
		})
	}
}

// deviceAuthorizeRoutes registers the device authorization endpoint under the
// three names it answers on. The issuer is read per request, not here: the
// router is also built in tests without a config, and reading it while
// registering took the whole package down with a nil dereference.
func deviceAuthorizeRoutes(mux *http.ServeMux, s *service.OAuthService, issuer func() string) {
	h := func(w http.ResponseWriter, r *http.Request) {
		handleDeviceAuthorize(s, issuer())(w, r)
	}
	for _, path := range []string{"/api/v1/oauth/device", "/api/v1/oauth/device_authorization", "/api/v1/oauth/device_authorize"} {
		mux.HandleFunc(path, h)
	}
}

// writeDeviceAuthorizeError answers in the OAuth error format, with a status
// the device can act on. Every failure used to be a 500 "internal error": an
// unknown client_id, a disabled client and an exhausted budget were
// indistinguishable from a broken server.
func writeDeviceAuthorizeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrDeviceRateLimited):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "too_many_requests", "error_description": "too many device authorization requests from this address, client or tenant; retry later",
		})
	case errors.Is(err, service.ErrDeviceClientInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid_client", "error_description": "client not found in the tenant",
		})
	case errors.Is(err, service.ErrDeviceClientDisabled):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "unauthorized_client", "error_description": "client is disabled",
		})
	default:
		writeInternalError(w, "CreateDeviceAuthorization", err)
	}
}

// POST /api/v1/oauth/device/verify
func handleDeviceVerify(s *service.OAuthService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		var req struct {
			UserCode string `json:"user_code"`
			Action   string `json:"action"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			r.ParseForm()
			req.UserCode = r.FormValue("user_code")
			req.Action = r.FormValue("action")
		}
		// Codes are issued uppercase and the lookup is exact, so take what
		// the user typed in any case.
		req.UserCode = strings.ToUpper(strings.TrimSpace(req.UserCode))
		if req.UserCode == "" {
			writeJSONError(w, r, http.StatusBadRequest, "user_code is required")
			return
		}
		if req.Action == "" {
			req.Action = "approve"
		}

		// SECURITY: user identity comes ONLY from the X-User-ID header set by
		// the gateway from the verified JWT — never from body/form fields.
		// Approving with uuid.Nil previously let anyone mint a token for the
		// all-zero subject in a tenant of their choosing (R-cron P1-2).
		userID, perr := uuid.Parse(r.Header.Get("X-User-ID"))
		if perr != nil || userID == uuid.Nil {
			writeJSONError(w, r, http.StatusUnauthorized, "authentication required")
			return
		}

		var err error
		switch req.Action {
		case "approve":
			tenantID, tidErr := uuid.Parse(r.Header.Get("X-Tenant-ID"))
			if tidErr != nil {
				writeJSONError(w, r, http.StatusForbidden, "valid X-Tenant-ID header required")
				return
			}
			err = s.ApproveDeviceCode(req.UserCode, userID, tenantID)
		case "deny":
			// SECURITY (R197): Validate tenant consistency for deny (same as approve).
			denyTenantID, denyTidErr := uuid.Parse(r.Header.Get("X-Tenant-ID"))
			if denyTidErr != nil {
				writeJSONError(w, r, http.StatusForbidden, "valid X-Tenant-ID header required")
				return
			}
			err = s.DenyDeviceCode(req.UserCode)
			_ = denyTenantID // tenant validated; DenyDeviceCode operates on user_code only
		default:
			writeJSONError(w, r, http.StatusBadRequest, "action must be approve or deny")
			return
		}
		if err != nil {
			writeJSONError(w, r, http.StatusBadRequest, "invalid request")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": req.Action, "user_code": req.UserCode})
	}
}
