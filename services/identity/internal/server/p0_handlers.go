package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	neturl "net/url"
	"strings"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/repository"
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
	// (#53 R256) Hostname() is case-preserving: LOCALHOST/LocalHost slipped
	// past the literal compare and DNS resolves them to 127.0.0.1.
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return fmt.Errorf("localhost URLs not allowed")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return fmt.Errorf("internal network URLs not allowed")
		}
	} else if inetAtonLiteral(host) {
		// (#53 R256 sa-157) netip REJECTED this host but it is all
		// digits/dots or 0x-hex - the system resolver's inet_aton will
		// still map it to an IPv4 address (e.g. 2130706433 == 127.0.0.1).
		// Canonical dotted quads parse fine above and never land here.
		return fmt.Errorf("internal network URLs not allowed")
	}
	// inetAtonLiteral reports whether host is a non-canonical IPv4 literal
	// form - decimal ("2130706433"), hex ("0x7f000001"), or partial quads
	// ("127.1") - that netip.ParseAddr REJECTS but the system resolver's
	// inet_aton ACCEPTS as 127.0.0.1-class addresses. Such hosts must not
	// reach the allow branch. (#53 R256, sa-157 P2 rider)

	if len(rawURL) > 2048 {
		return fmt.Errorf("URL exceeds 2048 characters")
	}
	return nil
}

func inetAtonLiteral(host string) bool {
	if host == "" {
		return false
	}
	if strings.HasPrefix(host, "0x") {
		for _, c := range host[2:] {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || c == '.') {
				return false
			}
		}
		return len(host) > 2
	}
	for _, c := range host {
		if (c < '0' || c > '9') && c != '.' {
			return false
		}
	}
	return true
}

// KB-259: SuspendTenant / ActivateTenant
// POST /api/v1/tenants/{id}/suspend
// POST /api/v1/tenants/{id}/activate
func (h *HTTPHandler) handleTenantSuspendActivate(w http.ResponseWriter, r *http.Request, tenantID, action string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#959 R59) in-service platform-admin gate: the org twin
	// (tenant_action_handler.go) carries an explicit SECURITY (P0) gate;
	// this leg relied on the gateway platform-only prefix alone, so a
	// direct connect (or a relay-authenticated peer while the relay
	// secret is unset) could suspend/activate any tenant.
	if !hasPlatformAdminScope(r) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}

	newStatus := "suspended"
	if action == "activate" {
		newStatus = "active"
	}

	// Prevent suspending the default (bootstrap) tenant
	if tenantID == "default" || tenantID == defaultTenantID().String() {
		if action == "suspend" {
			writeJSONError(w, http.StatusForbidden, "cannot suspend default tenant")
			return
		}
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}

	tag, err := pool.Exec(r.Context(), `
		UPDATE tenants SET status = $1, updated_at = NOW()
		WHERE id::text = $2 OR slug = $2`, newStatus, tenantID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to update tenant status")
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSONError(w, http.StatusNotFound, "tenant not found")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id": tenantID,
		"status":    newStatus,
		"action":    action,
	})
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
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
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
		writeJSONError(w, http.StatusInternalServerError, "failed to start transaction")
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
	deletions := repository.UserOwnedTables // (#379 R187) single source of truth - was a 16-table hand-synced copy
	for _, name := range deletions {
		if _, err := tx.Exec(r.Context(), "DELETE FROM "+name+" WHERE user_id = $1 AND tenant_id = $2", userID, tenantID); err != nil {
			slog.Error("GDPR delete: failed to clean up table", "table", name, "error", err)
			tx.Rollback(r.Context())
			writeJSONError(w, http.StatusInternalServerError, "failed to delete user data from "+name)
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
		writeJSONError(w, http.StatusInternalServerError, "failed to delete account")
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to commit deletion")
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

// KB-260: Global key rotation
// POST /api/v1/admin/keys/rotate
func (h *HTTPHandler) handleKeyRotation(w http.ResponseWriter, r *http.Request) {
	// (#911 R42) gate-first (#908 principle): platform key material
	// mutation gets the in-service scope gate even while the handler is
	// an honest 501 pointing at the auth service's real implementation.
	if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "platform admin scope required")
		return
	}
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

	// (#717 R75 sa-41 F1) this identity twin fabricated success: it minted
	// a random key id and answered 200 "rotated" with a 24h-grace message
	// while performing ZERO key operations (no generation, no persistence,
	// no grace registration) - and the ops runbook pointed at it. The real,
	// repo-backed rotation lives in the auth service; honest 501 per the
	// #53 fabricated-action canon.
	writeJSONError(w, http.StatusNotImplemented,
		"key rotation is not implemented in identity; use the auth service POST /api/v1/admin/keys/rotate/{jwt_signing|scep_ca|webhook_hmac}")
}
