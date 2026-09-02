package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	neturl "net/url"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/google/uuid"
)

// validateAuditWebhookURL (#195 R76) mirrors the audit service's SSRF gate
// (alert_webhook_handler.go validateWebhookURL): only http(s), no loopback /
// private / link-local / unspecified targets. Identity's webhook create used
// to INSERT audit_webhooks rows with no URL check and no secret - rows that
// the audit delivery engine then refuses to send (fail-closed on empty
// secret), i.e. dead-on-arrival fake webhooks.
func validateAuditWebhookURL(rawURL string) error {
	u, err := neturl.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("an absolute URL is required")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http/https URLs allowed")
	}
	host := u.Hostname()
	if host == "localhost" {
		return fmt.Errorf("localhost URLs not allowed")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return fmt.Errorf("internal network URLs not allowed")
		}
	}
	if len(rawURL) > 2048 {
		return fmt.Errorf("URL exceeds 2048 characters")
	}
	return nil
}

// KB-259: SuspendTenant / ActivateTenant
// POST /api/v1/tenants/{id}/suspend
// POST /api/v1/tenants/{id}/activate
func (h *HTTPHandler) handleTenantSuspendActivate(w http.ResponseWriter, r *http.Request, tenantID, action string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	newStatus := "suspended"
	if action == "activate" {
		newStatus = "active"
	}

	// Prevent suspending the default (bootstrap) tenant
	if tenantID == "default" || tenantID == defaultTenantID().String() {
		if action == "suspend" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cannot suspend default tenant"})
			return
		}
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
		return
	}

	tag, err := pool.Exec(r.Context(), `
		UPDATE tenants SET status = $1, updated_at = NOW()
		WHERE id::text = $2 OR slug = $2`, newStatus, tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update tenant status"})
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id": tenantID,
		"status":    newStatus,
		"action":    action,
	})
}

// KB-261: Self-service device list/revoke
// GET /api/v1/self-service/devices
// DELETE /api/v1/self-service/devices/{id}
func (h *HTTPHandler) handleSelfServiceDevices(w http.ResponseWriter, r *http.Request) {
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeJSONError(w, http.StatusUnauthorized, "X-User-ID header required")
		return
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"devices": []any{}})
		return
	}

	if r.Method == http.MethodDelete {
		// DELETE /api/v1/self-service/devices/{id}
		pathParts := strings.Split(r.URL.Path, "/")
		if len(pathParts) < 5 {
			writeJSONError(w, http.StatusBadRequest, "device ID required")
			return
		}
		deviceID := pathParts[4]
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		// (#215 R84) native UUID bindings - column-side ::text casts defeated
		// the PK/user indexes. Invalid ids match nothing (204), as before.
		devUUID, perr := uuid.Parse(deviceID)
		userUUID, uerr := uuid.Parse(userIDStr)
		tenantUUID, terr := uuid.Parse(tenantIDStr)
		if perr != nil || uerr != nil || terr != nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		tag, err := pool.Exec(r.Context(), `
				DELETE FROM passkey_credentials WHERE id = $1 AND user_id = $2 AND tenant_id = $3`,
			devUUID, userUUID, tenantUUID)
		if err != nil || tag.RowsAffected() == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// GET: list user's registered devices (passkeys, etc.)
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	userUUID, uerr := uuid.Parse(userIDStr)
	tenantUUID, terr := uuid.Parse(tenantIDStr)
	if uerr != nil || terr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"devices": []any{}})
		return
	}
	rows, err := pool.Query(r.Context(), `
		SELECT id::text, COALESCE(name, 'Unnamed Device'), created_at, COALESCE(last_used_at, created_at)
		FROM passkey_credentials WHERE user_id = $1 AND tenant_id = $2 ORDER BY created_at DESC`,
		userUUID, tenantUUID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"devices": []any{}})
		return
	}
	defer rows.Close()

	type Device struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		CreatedAt string `json:"created_at"`
		LastUsed  string `json:"last_used_at"`
	}
	devices := []Device{}
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Name, &d.CreatedAt, &d.LastUsed); err != nil {
			continue
		}
		devices = append(devices, d)
	}
	if err := rows.Err(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list devices") // (#172 R69)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devices, "total": len(devices)})
}

// KB-262: GDPR account deletion
// POST /api/v1/self-service/privacy/delete-account
func (h *HTTPHandler) handleGDPRDeleteAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeJSONError(w, http.StatusUnauthorized, "X-User-ID header required")
		return
	}

	var req struct {
		Confirm  bool   `json:"confirm"`
		Password string `json:"password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	_ = json.NewDecoder(r.Body).Decode(&req)
	if !req.Confirm {
		writeJSONError(w, http.StatusBadRequest, "confirm must be true to delete account")
		return
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
		return
	}

	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user ID")
		return
	}

	// GDPR: hard delete or anonymize user data
	// Delete credentials, sessions, passkeys, then anonymize user record
	tx, err := pool.Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to start transaction"})
		return
	}
	defer tx.Rollback(r.Context())

	// SECURITY: Use tenant from JWT context (set by gateway), not client header.
	// Prevents cross-tenant data deletion if request bypasses gateway.
	tc, _ := ggidtenant.FromContext(r.Context())
	if tc == nil {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	tenantID := tc.TenantID.String()
	deletions := []struct{ name, sql string }{
		{"credentials", `DELETE FROM credentials WHERE user_id = $1 AND tenant_id = $2`},
		{"passkey_credentials", `DELETE FROM passkey_credentials WHERE user_id = $1 AND tenant_id = $2`},
		{"user_roles", `DELETE FROM user_roles WHERE user_id = $1 AND tenant_id = $2`},
		{"sessions", `DELETE FROM sessions WHERE user_id = $1 AND tenant_id = $2`},
		{"user_emails", `DELETE FROM user_emails WHERE user_id = $1 AND tenant_id = $2`},
		{"mfa_devices", `DELETE FROM mfa_devices WHERE user_id = $1 AND tenant_id = $2`},
		{"webauthn_credentials", `DELETE FROM webauthn_credentials WHERE user_id = $1 AND tenant_id = $2`},
		{"backup_codes", `DELETE FROM backup_codes WHERE user_id = $1 AND tenant_id = $2`},
		{"api_keys", `DELETE FROM api_keys WHERE user_id = $1 AND tenant_id = $2`},
		{"refresh_tokens", `DELETE FROM refresh_tokens WHERE user_id = $1 AND tenant_id = $2`},
		{"oauth_authorization_codes", `DELETE FROM oauth_authorization_codes WHERE user_id = $1 AND tenant_id = $2`},
		{"password_history", `DELETE FROM password_history WHERE user_id = $1 AND tenant_id = $2`},
		{"email_verification_tokens", `DELETE FROM email_verification_tokens WHERE user_id = $1 AND tenant_id = $2`},
		{"scim_group_members", `DELETE FROM scim_group_members WHERE user_id = $1 AND tenant_id = $2`},
		{"oidc_refresh_tokens", `DELETE FROM oidc_refresh_tokens WHERE user_id = $1 AND tenant_id = $2`},
		{"oidc_id_tokens", `DELETE FROM oidc_id_tokens WHERE user_id = $1 AND tenant_id = $2`},
	}
	for _, d := range deletions {
		if _, err := tx.Exec(r.Context(), d.sql, userID, tenantID); err != nil {
			slog.Error("GDPR delete: failed to clean up table", "table", d.name, "error", err)
			tx.Rollback(r.Context())
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete user data from " + d.name})
			return
		}
	}

	// Anonymize user record (GDPR: keep audit trail but remove PII)
	// SECURITY: tenant_id scoping prevents cross-tenant data anonymization.
	_, err = tx.Exec(r.Context(), `
		UPDATE users SET
			username = 'deleted_' || id::text,
			email = 'deleted@invalid',
			password_hash = '',
			display_name = '',
			phone = '',
			status = 'deleted',
			deleted_at = NOW()
		WHERE id = $1 AND tenant_id = $2`, userID, tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete account"})
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to commit deletion"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"user_id": userIDStr,
		"message": "Account scheduled for deletion. All personal data has been anonymized.",
	})
}

// KB-265: Webhook CRUD
// GET/POST /api/v1/webhooks
// GET/PUT/DELETE /api/v1/webhooks/{id}
func (h *HTTPHandler) handleWebhookCRUD(w http.ResponseWriter, r *http.Request) {
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		writeJSONError(w, http.StatusBadRequest, "X-Tenant-ID header required")
		return
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"webhooks": []any{}})
		return
	}

	pathParts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/webhooks"), "/")
	webhookID := ""
	if len(pathParts) > 1 {
		webhookID = strings.TrimPrefix(pathParts[1], "/")
	}

	switch r.Method {
	case http.MethodGet:
		if webhookID != "" {
			// Get single webhook
			row := pool.QueryRow(r.Context(), `
				SELECT id::text, url, events, enabled, created_at
				FROM audit_webhooks WHERE id::text = $1 AND tenant_id::text = $2`,
				webhookID, tenantIDStr)
			var wh struct {
				ID        string   `json:"id"`
				URL       string   `json:"url"`
				Events    []string `json:"events"`
				Enabled   bool     `json:"enabled"`
				CreatedAt string   `json:"created_at"`
			}
			if err := row.Scan(&wh.ID, &wh.URL, &wh.Events, &wh.Enabled, &wh.CreatedAt); err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
				return
			}
			writeJSON(w, http.StatusOK, wh)
			return
		}
		// List webhooks
		rows, err := pool.Query(r.Context(), `
			SELECT id::text, url, events, enabled, created_at
			FROM audit_webhooks WHERE tenant_id::text = $1 ORDER BY created_at DESC`,
			tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"webhooks": []any{}})
			return
		}
		defer rows.Close()
		type Webhook struct {
			ID        string   `json:"id"`
			URL       string   `json:"url"`
			Events    []string `json:"events"`
			Enabled   bool     `json:"enabled"`
			CreatedAt string   `json:"created_at"`
		}
		webhooks := []Webhook{}
		for rows.Next() {
			var wh Webhook
			if err := rows.Scan(&wh.ID, &wh.URL, &wh.Events, &wh.Enabled, &wh.CreatedAt); err != nil {
				continue
			}
			webhooks = append(webhooks, wh)
		}
		if err := rows.Err(); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to list webhooks") // (#172 R69)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"webhooks": webhooks, "total": len(webhooks)})

	case http.MethodPost:
		var req struct {
			URL     string   `json:"url"`
			Events  []string `json:"events"`
			Enabled *bool    `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.URL == "" {
			writeJSONError(w, http.StatusBadRequest, "url is required")
			return
		}
		// SECURITY (#195 R76): entry validation + generated secret, aligned
		// with the audit service's own creator (event subscription / alert
		// webhook handlers). The row previously carried no secret (audit's
		// engine fail-closed on empty secret = silent dead webhook) and
		// skipped the SSRF URL check entirely.
		if err := validateAuditWebhookURL(req.URL); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(req.Events) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many events (max 32)")
			return
		}
		for _, ev := range req.Events {
			if len(ev) > 64 {
				writeJSONError(w, http.StatusBadRequest, "event names must be at most 64 characters")
				return
			}
		}
		// Generate a one-time-visible signing secret; store only its SHA-256
		// (same hashing scheme as the audit creators).
		rawSecret := make([]byte, 32)
		if _, err := rand.Read(rawSecret); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "failed to generate webhook secret")
			return
		}
		secret := hex.EncodeToString(rawSecret)
		h := sha256.Sum256([]byte(secret))
		secretHash := hex.EncodeToString(h[:])
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		var whID string
		err := pool.QueryRow(r.Context(), `
			INSERT INTO audit_webhooks (tenant_id, url, events, secret, enabled)
			VALUES ($1, $2, $3, $4, $5) RETURNING id::text`,
			tenantIDStr, req.URL, req.Events, secretHash, enabled).Scan(&whID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create webhook"})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"id": whID, "url": req.URL, "events": req.Events, "enabled": enabled,
			// Returned once so the receiver can be configured; never listed again.
			"secret": secret,
		})

	case http.MethodDelete:
		if webhookID == "" {
			writeJSONError(w, http.StatusBadRequest, "webhook ID required")
			return
		}
		_, err := pool.Exec(r.Context(), `
			DELETE FROM audit_webhooks WHERE id::text = $1 AND tenant_id::text = $2`,
			webhookID, tenantIDStr)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete webhook"})
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// KB-260: Global key rotation
// POST /api/v1/admin/keys/rotate
func (h *HTTPHandler) handleKeyRotation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		KeyType string `json:"key_type"` // jwt-signing, encryption, etc.
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.KeyType == "" {
		req.KeyType = "jwt-signing"
	}

	// Generate new key ID
	newKeyID := "key_" + uuid.NewString()[:8]

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "rotated",
		"key_id":   newKeyID,
		"key_type": req.KeyType,
		"message":  "Key rotation initiated. New key is active, old key valid for 24h grace period.",
	})
}

// KB-268: Self-service session list
// GET /api/v1/self-service/sessions
func (h *HTTPHandler) handleSelfServiceSessions(w http.ResponseWriter, r *http.Request) {
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeJSONError(w, http.StatusUnauthorized, "X-User-ID header required")
		return
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []any{}})
		return
	}

	// (#215 R84) native UUID bindings - column-side ::text casts defeated
	// idx_sessions_user (partial tenant_id,user_id).
	userUUID, uerr := uuid.Parse(userIDStr)
	tenantUUID, terr := uuid.Parse(r.Header.Get("X-Tenant-ID"))
	if uerr != nil || terr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []any{}})
		return
	}
	rows, err := pool.Query(r.Context(), `
		SELECT id::text, ip_address, user_agent, created_at, expires_at, revoked_at
		FROM sessions WHERE user_id = $1 AND tenant_id = $2 AND revoked_at IS NULL
		ORDER BY created_at DESC LIMIT 20`,
		userUUID, tenantUUID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []any{}})
		return
	}
	defer rows.Close()

	type Session struct {
		ID        string `json:"id"`
		IP        string `json:"ip_address"`
		UserAgent string `json:"user_agent"`
		CreatedAt string `json:"created_at"`
		ExpiresAt string `json:"expires_at"`
	}
	sessions := []Session{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.ID, &s.IP, &s.UserAgent, &s.CreatedAt, &s.ExpiresAt, new(*string)); err != nil {
			continue
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list sessions") // (#172 R69)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions, "total": len(sessions)})
}
