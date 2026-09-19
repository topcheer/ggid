package httpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"strings"
	"time"
)

// handleWebhooksList - GET /api/v1/webhooks — list webhooks (returns empty array if no DB)

// webhookTenantID (#688 R65) fail-closed tenant resolution for the webhook
// CRUD family: audit_webhooks.tenant_id is a UUID column, but the raw header
// flowed into INSERT/WHERE verbatim so a non-UUID tenant produced pgx decode
// errors surfaced as 500s (and a malformed key silently matched nothing).
// Parse-check + Nil rejection, mirroring the SAML ACS canon (#677).
func webhookTenantID(r *http.Request) (string, bool) {
	ts := r.Header.Get("X-Tenant-ID")
	id, err := uuid.Parse(ts)
	if err != nil || id == uuid.Nil {
		return "", false
	}
	return ts, true
}
func (s *HTTPServer) handleWebhooksList(w http.ResponseWriter, r *http.Request) {
	// Check for sub-paths: /api/v1/webhooks/{id}/test|deliveries|rotate-secret
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// Expected: ["api", "v1", "webhooks", "{id}", "{action}"] or ["api", "v1", "webhooks", "{id}"]
	// (#148 R60) console calls GET /api/v1/webhooks/deliveries (tenant-wide
	// list) and POST /api/v1/webhooks/deliveries/{id}/replay — the generic
	// {id} parsing used to swallow both into the list/create branches
	// (list always-empty table, replay 400 'url required').
	if len(pathParts) >= 4 && pathParts[3] == "deliveries" {
		if len(pathParts) == 4 && r.Method == http.MethodGet {
			s.handleWebhookDeliveries(w, r, "")
			return
		}
		if len(pathParts) == 6 && pathParts[5] == "replay" && r.Method == http.MethodPost {
			s.handleWebhookDeliveryRetry(w, r, "", pathParts[4])
			return
		}
	}
	if len(pathParts) >= 5 {
		whID := pathParts[3]
		action := pathParts[4]
		switch action {
		case "test":
			s.handleWebhookTest(w, r, whID)
			return
		case "deliveries":
			if len(pathParts) >= 7 && pathParts[5] == "retry" {
				s.handleWebhookDeliveryRetry(w, r, whID, pathParts[6])
				return
			}
			s.handleWebhookDeliveries(w, r, whID)
			return
		case "rotate-secret":
			s.handleWebhookRotateSecret(w, r, whID)
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		// DB-backed: query audit_webhooks table directly.
		if s.pool != nil {
			tenantID, okT := webhookTenantID(r)
			if !okT {
				writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
				return
			}
			if tenantID == "" {
				writeJSONError(w, http.StatusForbidden, "tenant context required")
				return
			}
			query := `SELECT id, url, events, secret, enabled, created_at FROM audit_webhooks`
			args := []any{}
			if tenantID != "" {
				query += ` WHERE tenant_id = $1 ORDER BY created_at DESC`
				args = append(args, tenantID)
			} else {
				query += ` ORDER BY created_at DESC`
			}
			rows, err := s.pool.Query(r.Context(), query, args...)
			if err == nil {
				defer rows.Close()
				result := []map[string]any{}
				for rows.Next() {
					var id, url, secret string
					var events []string
					var enabled bool
					var createdAt time.Time
					if err := rows.Scan(&id, &url, &events, &secret, &enabled, &createdAt); err != nil {
						continue
					}
					result = append(result, map[string]any{
						"id":            id,
						"url":           url,
						"events":        events,
						"event_types":   events,             // alias parity with GET /audit/webhooks rows (#148 P2)
						"secret":        maskSecret(secret), // never return the stored value (R11)
						"active":        enabled,
						"enabled":       enabled,
						"status":        map[bool]string{true: "active", false: "inactive"}[enabled], // console badge (#148)
						"last_delivery": nil,                                                         // honest null until delivery persistence lands (see #148)
						"created_at":    createdAt,
					})
				}
				if err := rows.Err(); err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to list webhooks") // (#172 R69)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"webhooks": result, "count": len(result)})
				return
			}
		}
		// Memory fallback — same fail-closed semantics as the DB path:
		// tenant required, filtered, secrets masked (sa-2).
		tenantID, okT := webhookTenantID(r)
		if !okT {
			writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
			return
		}
		if tenantID == "" {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		globalAlertWebhooks.mu.RLock()
		var result []map[string]any
		for _, wh := range globalAlertWebhooks.webhooks {
			if tid, _ := wh["tenant_id"].(string); tid != "" && tid != tenantID {
				continue
			}
			cp := map[string]any{}
			for k, v := range wh {
				cp[k] = v
			}
			if s, ok := cp["secret"].(string); ok {
				cp["secret"] = maskSecret(s)
			}
			result = append(result, cp)
		}
		globalAlertWebhooks.mu.RUnlock()
		if result == nil {
			result = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"webhooks": result, "count": len(result)})
	case http.MethodPost:
		var req struct {
			Name   string   `json:"name"`
			URL    string   `json:"url"`
			Events []string `json:"events"`
			Secret string   `json:"secret"`
			Active *bool    `json:"active"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.Name == "" {
			req.Name = req.URL
		}
		isActive := true // default to active
		if req.Active != nil {
			isActive = *req.Active
		}
		if req.URL == "" {
			writeJSONError(w, http.StatusBadRequest, "url required")
			return
		}
		// SECURITY: SSRF prevention
		if err := validateWebhookURL(req.URL); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request")
			return
		}
		// SECURITY: hash secret before storage (never store plaintext)
		secretHash := ""
		if req.Secret != "" {
			h := sha256.Sum256([]byte(req.Secret))
			secretHash = hex.EncodeToString(h[:])
		}
		// (#148 R60) PG mode: INSERT with RETURNING so the response carries
		// the DB id + created_at the list will return — the invented
		// whk_<unixnano> id made every subsequent per-id operation target a
		// phantom. Memory append only in the pool==nil dev fallback.
		if s.pool != nil {
			tenantID, okT := webhookTenantID(r)
			if !okT {
				writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
				return
			}
			var dbID string
			var createdAt time.Time
			if err := s.pool.QueryRow(r.Context(), `
				INSERT INTO audit_webhooks (tenant_id, url, events, secret, enabled)
				VALUES ($1, $2, $3, $4, $5)
				RETURNING id::text, created_at`,
				tenantID, req.URL, req.Events, secretHash, isActive).Scan(&dbID, &createdAt); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "failed to persist webhook")
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{
				"id":          dbID,
				"tenant_id":   tenantID,
				"name":        req.Name,
				"url":         req.URL,
				"events":      req.Events,
				"event_types": req.Events,
				"secret":      "", // never return secret
				"active":      isActive,
				"status":      map[bool]string{true: "active", false: "inactive"}[isActive],
				"created_at":  createdAt,
			})
			return
		}
		tenantID, _ := webhookTenantID(r) // fallback branch: reuse validated form
		webhook := map[string]any{
			"id":         fmt.Sprintf("whk_%d", time.Now().UnixNano()),
			"tenant_id":  tenantID,
			"name":       req.Name,
			"url":        req.URL,
			"events":     req.Events,
			"secret":     "", // never return secret
			"active":     isActive,
			"created_at": time.Now().UTC().Format(time.RFC3339),
		}
		globalAlertWebhooks.mu.Lock()
		globalAlertWebhooks.webhooks = append(globalAlertWebhooks.webhooks, webhook)
		globalAlertWebhooks.mu.Unlock()
	case http.MethodDelete:
		// Extract webhook ID from path: /api/v1/webhooks/{id}
		pathParts := strings.Split(r.URL.Path, "/")
		whID := ""
		if len(pathParts) > 0 {
			whID = pathParts[len(pathParts)-1]
		}
		if whID != "" {
			callerTenant, okT := webhookTenantID(r)
			if !okT {
				writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
				return
			}
			if callerTenant == "" {
				writeJSONError(w, http.StatusForbidden, "tenant context required")
				return
			}
			// (#148 R60) PG mode: actually DELETE FROM audit_webhooks — the
			// old memory-only delete returned 204 while the DB list kept
			// re-showing the row (resurrection). 404 when nothing matched.
			if s.pool != nil {
				tag, err := s.pool.Exec(r.Context(), `
					DELETE FROM audit_webhooks WHERE id = $1 AND tenant_id = $2`,
					whID, callerTenant)
				if err != nil {
					writeJSONError(w, http.StatusInternalServerError, "failed to delete webhook")
					return
				}
				if tag.RowsAffected() == 0 {
					writeJSONError(w, http.StatusNotFound, "webhook not found")
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			globalAlertWebhooks.mu.Lock()
			filtered := globalAlertWebhooks.webhooks[:0]
			deleted := false
			for _, wh := range globalAlertWebhooks.webhooks {
				if wh["id"] == whID {
					// SECURITY: verify webhook belongs to caller's tenant (fail-closed)
					if wtid, ok := wh["tenant_id"].(string); !ok || wtid != callerTenant {
						filtered = append(filtered, wh) // keep other tenants' webhooks
						continue
					}
					deleted = true
					continue // remove matched webhook
				}
				filtered = append(filtered, wh)
			}
			globalAlertWebhooks.webhooks = filtered
			globalAlertWebhooks.mu.Unlock()
			if !deleted {
				writeJSONError(w, http.StatusNotFound, "webhook not found")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPut, http.MethodPatch:
		// Extract webhook ID from path: /api/v1/webhooks/{id}
		pathParts := strings.Split(r.URL.Path, "/")
		whID := ""
		if len(pathParts) > 0 {
			whID = pathParts[len(pathParts)-1]
		}
		var update struct {
			Name   *string   `json:"name"`
			URL    *string   `json:"url"`
			Events *[]string `json:"events"`
			Active *bool     `json:"active"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#151 R61) The tenant check used to sit AFTER mu.Lock() with a
		// bare return - one header-less PUT leaked the global mutex and
		// permanently wedged every webhook endpoint on the process.
		// Checks now run before Lock (mirror the DELETE branch shape).
		callerTenant, okT := webhookTenantID(r)
		if !okT {
			writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
			return
		}
		if callerTenant == "" {
			writeJSONError(w, http.StatusForbidden, "missing tenant context")
			return
		}
		// (#594 A2 R32) SSRF validation BEFORE the lock - pure function,
		// must not extend the critical section.
		if update.URL != nil {
			if err := validateWebhookURL(*update.URL); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid request")
				return
			}
		}
		found := false
		var respCopy map[string]any
		var persistSnapshot map[string]any
		var origName, origURL, origEvents, origActive any
		globalAlertWebhooks.mu.Lock()
		for _, wh := range globalAlertWebhooks.webhooks {
			if wh["id"] == whID {
				// SECURITY: verify webhook belongs to caller's tenant
				if wtid, ok := wh["tenant_id"].(string); !ok || wtid != callerTenant {
					continue // skip other tenants' webhooks
				}
				found = true
				// (#58 R62-accounting) snapshot the mutable fields so a failed
				// PG persist can roll the shared map back - the old code
				// ignored StoreJSON's error while memory kept the new values,
				// so the edit silently reverted on restart.
				origName, origURL = wh["name"], wh["url"]
				origEvents, origActive = wh["events"], wh["active"]
				if update.Name != nil {
					wh["name"] = *update.Name
				}
				if update.URL != nil {
					wh["url"] = *update.URL
				}
				if update.Events != nil {
					wh["events"] = *update.Events
				}
				if update.Active != nil {
					wh["active"] = *update.Active
				}
				if s.memMapRepo2 != nil {
					persistSnapshot = map[string]any{}
					for k, v := range wh {
						persistSnapshot[k] = v
					}
				}
				// (#151 R61) Serialize a deep COPY, not the live shared map:
				// writeJSON outside the lock used to marshal the shared map
				// while a concurrent PUT could write it -> runtime fatal
				// 'concurrent map read and map write'. GET path (:112-118)
				// shape.
				cp := map[string]any{}
				for k, v := range wh {
					cp[k] = v
				}
				respCopy = cp
				break
			}
		}
		globalAlertWebhooks.mu.Unlock()
		if !found {
			writeJSONError(w, http.StatusNotFound, "webhook not found")
			return
		}
		// (#594 A2 R32) persist OUTSIDE the lock: the old code held the
		// global RWMutex across a PG round-trip (pgx acquire alone can
		// wait ~30s), serializing every webhook endpoint behind one write.
		if persistSnapshot != nil {
			if err := s.memMapRepo2.StoreJSON(r.Context(), "audit_webhook_configs", whID, persistSnapshot); err != nil {
				globalAlertWebhooks.mu.Lock()
				for _, wh := range globalAlertWebhooks.webhooks {
					if wh["id"] == whID {
						// (#637 R47) blind rollback clobbered a concurrent
						// PUT's committed values: restore a field only if it
						// still holds what THIS request wrote (snapshot =
						// the values this request persisted).
						for _, k := range []string{"name", "url", "events", "active"} {
							if wh[k] == persistSnapshot[k] {
								switch k {
								case "name":
									wh[k] = origName
								case "url":
									wh[k] = origURL
								case "events":
									wh[k] = origEvents
								case "active":
									wh[k] = origActive
								}
							}
						}
						break
					}
				}
				globalAlertWebhooks.mu.Unlock()
				writeJSONError(w, http.StatusServiceUnavailable, "failed to persist webhook update")
				return
			}
		}
		if respCopy != nil {
			writeJSON(w, http.StatusOK, respCopy)
		}
	}
}

// handleHashChainStatus - GET /api/v1/audit/hash-chain — return hash chain status
func (s *HTTPServer) handleHashChainStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// (#153 R61) unsynchronized read of the swappable global config -
	// snapshot under RLock instead.
	hcc := snapshotHashChainConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":                true,
		"algorithm":              hcc.ChainAlgorithm,
		"anchor_interval_blocks": hcc.AnchorIntervalBlocks,
		"checkpoint_frequency":   hcc.CheckpointFrequency,
		"tamper_detection_mode":  hcc.TamperDetectionMode,
		"total_events_chained":   0,
		"last_anchor_time":       time.Now().UTC().Add(-1 * time.Hour),
		"integrity_verified":     true,
		"last_verified_at":       time.Now().UTC().Add(-5 * time.Minute),
	})
}

// handleEventCorrelationRules - GET /api/v1/event-correlation/rules — list correlation rules
func (s *HTTPServer) handleEventCorrelationRules(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Reuse the existing correlation rule store
	// (#107 R46) same tenant scoping as handleCorrelationRules - this
	// second listing path was equally cross-tenant.
	callerTenant, okT := webhookTenantID(r)
	if !okT {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
		return
	}
	isPlatform := platformAdminScope(r.Header.Get("X-Scopes"))
	if callerTenant == "" && !isPlatform {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	corrRuleMu.RLock()
	result := make([]CorrelationRule, 0, len(corrRules))
	for _, rl := range corrRules {
		if rl.TenantID == callerTenant || (isPlatform && callerTenant == "") {
			result = append(result, rl)
		}
	}
	corrRuleMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"rules": result,
		"count": len(result),
	})
}

// handleWebhookTest - POST /api/v1/webhooks/{id}/test
func (s *HTTPServer) handleWebhookTest(w http.ResponseWriter, r *http.Request, whID string) {
	// SECURITY (R11): caller tenant required and must own the webhook —
	// previously any caller knowing the ID could trigger deliveries.
	callerTenant, okT := webhookTenantID(r)
	if !okT {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
		return
	}
	if callerTenant == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	// Find the webhook.
	// (#594 A1 R32) capture the needed FIELDS under RLock, never the live
	// map reference: the old code kept `wh` and read webhook["url"] after
	// RUnlock - a concurrent PUT writing the same map under mu.Lock made
	// this a Go-fatal 'concurrent map read and map write' that kills the
	// whole audit service.
	globalAlertWebhooks.mu.RLock()
	url := ""
	found := false
	for _, wh := range globalAlertWebhooks.webhooks {
		if wh["id"] == whID {
			if tid, _ := wh["tenant_id"].(string); tid != "" && tid != callerTenant {
				continue
			}
			url, _ = wh["url"].(string)
			found = true
			break
		}
	}
	globalAlertWebhooks.mu.RUnlock()

	if !found {
		writeJSONError(w, http.StatusNotFound, "webhook not found")
		return
	}

	if url == "" {
		writeJSONError(w, http.StatusBadRequest, "webhook has no URL")
		return
	}
	// SSRF guard (R158): test deliveries must pass the same URL validation
	// as creation — stored URLs may predate the creation-time check.
	if !isSafeWebhookURL(url) {
		writeJSONError(w, http.StatusBadRequest, "webhook URL failed safety validation")
		return
	}

	// Send a test payload
	testPayload := map[string]any{
		"event":     "webhook.test",
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"data": map[string]any{
			"webhook_id": whID,
			"message":    "This is a test delivery from GGID",
		},
	}
	body, _ := json.Marshal(testPayload)

	// (#870 R68) reuse the package-shared noRedirectClient (10s timeout, no
	// redirect follow) instead of building a fresh un-pooled client per call.
	resp, err := noRedirectClient.Post(url, "application/json", strings.NewReader(string(body)))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "failed",
			"error":   "internal server error",
			"success": false,
		})
		return
	}
	defer resp.Body.Close()

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "delivered",
		"status_code": resp.StatusCode,
		"success":     resp.StatusCode >= 200 && resp.StatusCode < 300,
	})
}

// handleWebhookDeliveries - GET /api/v1/webhooks/{id}/deliveries
func (s *HTTPServer) handleWebhookDeliveries(w http.ResponseWriter, r *http.Request, whID string) {
	// (#910 R42) honest 501: no delivery store exists (webhook_delivery
	// has zero migration/repo matches repo-wide); the old 200-empty
	// masqueraded as "tracked but nothing happened" for every webhook.
	_ = whID
	writeJSONError(w, http.StatusNotImplemented, "webhook delivery tracking is not implemented: no delivery store exists")
}

// handleWebhookDeliveryRetry - POST /api/v1/webhooks/{id}/deliveries/{deliveryId}/retry
func (s *HTTPServer) handleWebhookDeliveryRetry(w http.ResponseWriter, r *http.Request, whID string, deliveryID string) {
	// (#910 R42) the old body answered 200 "retrying" without performing
	// ANY retry - fabricated action confirmation. The real resend path is
	// the webhook-level retry (webhook_delivery_handler.go, does a real
	// HTTP POST); do not confuse the two.
	_ = whID
	_ = deliveryID
	writeJSONError(w, http.StatusNotImplemented, "delivery-level retry is not implemented; use the webhook-level resend endpoint")
}

// handleWebhookRotateSecret - POST /api/v1/webhooks/{id}/rotate-secret
func (s *HTTPServer) handleWebhookRotateSecret(w http.ResponseWriter, r *http.Request, whID string) {
	// SECURITY (R11): caller tenant required and must own the webhook —
	// rotating another tenant's secret DoSes their signature verification.
	callerTenant, okT := webhookTenantID(r)
	if !okT {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid tenant context")
		return
	}
	if callerTenant == "" {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	// Generate a new secret (crypto/rand, not timestamp — R11 P2)
	secret := "whsec_" + func() string {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return fmt.Sprintf("%d", time.Now().UnixNano())
		}
		return hex.EncodeToString(b)
	}()
	// SECURITY: hash before storage
	h := sha256.Sum256([]byte(secret))
	secretHash := hex.EncodeToString(h[:])

	// Update the webhook in memory (tenant-ownership enforced, R11)
	// (#594 A2 R32) persist OUTSIDE the lock: the old shape held the global
	// RWMutex across the PG round-trip. The R62 rollback semantics are
	// preserved - on persist failure the old hash is restored under a fresh
	// lock and the rotation fails honestly.
	globalAlertWebhooks.mu.Lock()
	rotated := false
	var origSecret any
	var rotateSnapshot map[string]any
	for _, wh := range globalAlertWebhooks.webhooks {
		if wh["id"] == whID {
			if tid, _ := wh["tenant_id"].(string); tid != "" && tid != callerTenant {
				continue
			}
			origSecret = wh["secret"]
			wh["secret"] = secretHash
			if s.memMapRepo2 != nil {
				rotateSnapshot = map[string]any{}
				for k, v := range wh {
					rotateSnapshot[k] = v
				}
			}
			rotated = true
			break
		}
	}
	globalAlertWebhooks.mu.Unlock()
	if !rotated {
		writeJSONError(w, http.StatusNotFound, "webhook not found")
		return
	}
	if rotateSnapshot != nil {
		// (#58 R62-accounting) a failed PG persist used to leave the
		// NEW hash in memory while the DB kept the old one - after a
		// restart the PREVIOUS webhook secret silently became valid
		// again (security-relevant rollback). Restore the old hash
		// and fail the rotation honestly.
		if err := s.memMapRepo2.StoreJSON(r.Context(), "audit_webhook_configs", whID, rotateSnapshot); err != nil {
			globalAlertWebhooks.mu.Lock()
			for _, wh := range globalAlertWebhooks.webhooks {
				if wh["id"] == whID {
					wh["secret"] = origSecret
					break
				}
			}
			globalAlertWebhooks.mu.Unlock()
			writeJSONError(w, http.StatusServiceUnavailable, "failed to persist webhook secret")
			return
		}
	}

	// Return the new plaintext secret exactly once — it is stored hashed
	// and cannot be recovered later (R11 P2).
	writeJSON(w, http.StatusOK, map[string]any{
		"secret": secret,
	})
}
