package httpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	neturl "net/url"
	"os"
	"sync"

	"github.com/google/uuid"
	"strings"
)

type alertWebhookConfig struct {
	mu       sync.RWMutex
	webhooks []map[string]any
}

var globalAlertWebhooks = &alertWebhookConfig{}

// POST/GET/DELETE /api/v1/audit/alert-webhooks
// DB-backed: uses audit_alert_webhooks table. Falls back to in-memory when pool is nil.
// P1 fix: All operations now require and enforce tenant_id isolation.
func (s *HTTPServer) handleAlertWebhooks(w http.ResponseWriter, r *http.Request) {
	// Require tenant context for all operations
	tid := r.Header.Get("X-Tenant-ID")
	if tid == "" {
		writeJSONError(w, http.StatusForbidden, "missing tenant context")
		return
	}

	switch r.Method {
	case http.MethodGet:
		if s.pool != nil {
			rows, err := s.pool.Query(r.Context(), `
				SELECT id::text, url, COALESCE(secret, ''), active, created_at
				FROM audit_alert_webhooks WHERE tenant_id::text = $1 ORDER BY created_at DESC`, tid)
			if err == nil {
				defer rows.Close()
				webhooks := []map[string]any{}
				for rows.Next() {
					var id, url, secret string
					var active bool
					var created interface{}
					if err := rows.Scan(&id, &url, &secret, &active, &created); err != nil {
						// (#163 R66) failed rows used to serialize as
						// zero-valued hooks (id:"", active:false) in the 200
						// list - same fabrication family as #150/#161.
						slog.Warn("alert webhook row scan failed", "error", err)
						continue
					}
					webhooks = append(webhooks, map[string]any{
						"id": id, "url": url, "secret": maskSecret(secret), "active": active, "created_at": created,
					})
				}
				if err := rows.Err(); err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to list alert webhooks") // (#172 R69)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"webhooks": webhooks})
				return
			}
		}
		// In-memory fallback: filter by tenant
		globalAlertWebhooks.mu.RLock()
		defer globalAlertWebhooks.mu.RUnlock()
		filtered := []map[string]any{}
		for _, h := range globalAlertWebhooks.webhooks {
			if h["tenant_id"] == tid {
				filtered = append(filtered, h)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"webhooks": filtered})

	case http.MethodPost:
		var req struct {
			URL    string `json:"url"`
			Secret string `json:"secret"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if req.URL == "" {
			writeJSONError(w, http.StatusBadRequest, "url required")
			return
		}
		// SECURITY: SSRF prevention — reject localhost, private IPs, link-local
		if err := validateWebhookURL(req.URL); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		hookID := uuid.New().String()
		// SECURITY: hash the secret before storing (never store plaintext)
		secretHash := ""
		if req.Secret != "" {
			h := sha256.Sum256([]byte(req.Secret))
			secretHash = hex.EncodeToString(h[:])
		}
		hook := map[string]any{
			"id":        hookID,
			"url":       req.URL,
			"secret":    "", // never return secret in response
			"active":    true,
			"tenant_id": tid,
		}
		if s.pool != nil {
			_, err := s.pool.Exec(r.Context(), `
				INSERT INTO audit_alert_webhooks (id, tenant_id, url, secret, active)
				VALUES ($1, $2, $3, $4, true)`, hookID, tid, req.URL, secretHash)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to save webhook")
				return
			}
		} else {
			globalAlertWebhooks.mu.Lock()
			globalAlertWebhooks.webhooks = append(globalAlertWebhooks.webhooks, hook)
			globalAlertWebhooks.mu.Unlock()
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"id":        hookID,
			"url":       req.URL,
			"secret":    maskSecret(req.Secret),
			"active":    true,
			"tenant_id": tid,
		})

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSONError(w, http.StatusBadRequest, "id required")
			return
		}
		if s.pool != nil {
			_, err := s.pool.Exec(r.Context(), `DELETE FROM audit_alert_webhooks WHERE id::text = $1 AND tenant_id::text = $2`, id, tid)
			if err == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			// (#502 R289) a DB delete failure previously fell through to the
			// in-memory fallback: 204 with the DB row alive, or a 404 "not
			// found" that conflated delete-failure with nonexistence.
			slog.Error("alert webhook delete: DB failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "failed to delete webhook")
			return
		}
		// In-memory fallback: filter by id AND tenant
		globalAlertWebhooks.mu.Lock()
		defer globalAlertWebhooks.mu.Unlock()
		for i, h := range globalAlertWebhooks.webhooks {
			if h["id"] == id && h["tenant_id"] == tid {
				globalAlertWebhooks.webhooks = append(globalAlertWebhooks.webhooks[:i], globalAlertWebhooks.webhooks[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		writeJSONError(w, http.StatusNotFound, "webhook not found")

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// validateWebhookURL prevents SSRF by rejecting localhost, private IPs,
// link-local, and non-HTTP(S) schemes.
func validateWebhookURL(rawURL string) error {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http/https URLs allowed")
	}
	// (#53 R256) case-preserving Hostname + inet_aton literal forms must
	// not slip past the literals here (DNS backstop is skipped under
	// GGID_WEBHOOK_SKIP_DNS=true).
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "0.0.0.0" {
		return fmt.Errorf("localhost URLs not allowed")
	}
	if _, err := netip.ParseAddr(host); err != nil && inetAtonLiteral(host) {
		// (#53 R256 sa-157) netip-rejected but inet_aton-accepted literal
		// (decimal/hex/partial quad); canonical quads parse above.
		return fmt.Errorf("internal network URLs not allowed")
	}
	// inetAtonLiteral reports whether host is a non-canonical IPv4 literal
	// form - decimal ("2130706433"), hex ("0x7f000001"), or partial quads
	// ("127.1") - that netip.ParseAddr REJECTS but the system resolver's
	// inet_aton ACCEPTS as 127.0.0.1-class addresses. Such hosts must not
	// reach the allow branch. (#53 R256, sa-157 P2 rider)

	// Reject private network ranges (Unmap: 4-in-6 literals like
	// [::ffff:127.0.0.1] must not bypass the checks, sa-2)
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return fmt.Errorf("internal network URLs not allowed")
		}
		return nil
	}
	// Hostnames (e.g. kubernetes.default.svc, metadata.google.internal)
	// must not resolve to internal addresses (R11 P1: literal-IP check
	// alone let every internal DNS name through). The DNS check can be
	// disabled explicitly for tests/dev via env.
	if os.Getenv("GGID_WEBHOOK_SKIP_DNS") == "true" {
		return nil
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("webhook host does not resolve")
	}
	for _, ip := range ips {
		if addr, ok := netip.AddrFromSlice(ip); ok {
			a := addr.Unmap()
			if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsUnspecified() {
				return fmt.Errorf("webhook host resolves to internal address")
			}
		}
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
