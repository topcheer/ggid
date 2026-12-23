package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/idpconfig"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// handleClientIdPConfig manages the social sign-in connectors an OAuth client
// (an app) owns. An entry replaces the tenant's connector for that provider
// for that app (docs/design/social-connectors-per-app.md).
//
// Routes (dispatched from handleBranding):
//
//	GET    /api/v1/tenants/{id}/clients/{clientId}/idp-config             — list the app's entries
//	POST   /api/v1/tenants/{id}/clients/{clientId}/idp-config             — create
//	GET    /api/v1/tenants/{id}/clients/{clientId}/idp-config/{configId} — get
//	PUT    /api/v1/tenants/{id}/clients/{clientId}/idp-config/{configId} — update
//	DELETE /api/v1/tenants/{id}/clients/{clientId}/idp-config/{configId} — delete
//
// {clientId} is the app's OAuth client id (gcid_...). The body and the answer
// are the tenant's (handleIdPConfig), with client_id added to the answer.
//
// Authorization: the tenant's rule, check for check - tenant:admin (or
// platform:admin, which may target any tenant), the caller's tenant must be
// the path's tenant. Secrets inside config_json are encrypted at rest by the
// store and are never returned.
func (h *HTTPHandler) handleClientIdPConfig(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	// parts: ["api", "v1", "tenants", "{tenantID}", "clients", "{clientID}", "idp-config", ...]
	if len(parts) < 7 || parts[4] != "clients" || parts[6] != "idp-config" || len(parts) > 8 {
		writeJSONError(w, http.StatusBadRequest, "invalid client idp-config path")
		return
	}

	tenantID, err := uuid.Parse(parts[3])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid tenant_id")
		return
	}
	clientID := parts[5]
	if h.clientIdpConfigSvc == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "IdP config store unavailable")
		return
	}

	// SECURITY: admin scope for every method, as for the tenant's IdP configs -
	// these hold provider client secrets and Apple keys.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}

	// SECURITY: fail-closed tenant check, as handleIdPConfig does it. Context
	// first, then X-Tenant-ID (set by the gateway from the verified JWT). A
	// caller may only address its own tenant unless it holds platform:admin.
	ctx, tc, ok := resolveIdPTenantContext(r)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "tenant context required")
		return
	}
	if tc.TenantID != tenantID {
		if !sbHasPlatformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "cannot access another tenant's IdP config")
			return
		}
		// Platform admin acts on behalf of the target tenant.
		target := *tc
		target.TenantID = tenantID
		ctx = ggidtenant.WithContext(r.Context(), &target)
	}

	var configID *uuid.UUID
	if len(parts) == 8 {
		id, err := uuid.Parse(parts[7])
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid config id")
			return
		}
		configID = &id
	}

	switch {
	case r.Method == http.MethodGet && configID == nil:
		h.listClientIdPConfigs(w, ctx, tenantID, clientID)
	case r.Method == http.MethodPost && configID == nil:
		h.createClientIdPConfig(w, r, ctx, tenantID, clientID)
	case r.Method == http.MethodGet && configID != nil:
		h.getClientIdPConfig(w, ctx, *configID)
	case r.Method == http.MethodPut && configID != nil:
		h.updateClientIdPConfig(w, r, ctx, *configID)
	case r.Method == http.MethodDelete && configID != nil:
		h.deleteClientIdPConfig(w, ctx, *configID)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// newClientIdPConfigStore selects the persistence of app-level connectors, as
// newIdPConfigStore does for the tenant's: the encrypted Postgres store when
// a pool is configured, otherwise an in-memory store.
func newClientIdPConfigStore(pool *pgxpool.Pool) idpconfig.ClientStore {
	if pool == nil {
		return idpconfig.NewClientMemoryStore()
	}
	return idpconfig.NewClientPGStore(pool)
}

// clientIdPConfigResponse is the API view of an app's connector: the tenant's
// view plus the app it belongs to.
type clientIdPConfigResponse struct {
	idpConfigResponse
	ClientID string `json:"client_id"`
}

func (h *HTTPHandler) listClientIdPConfigs(w http.ResponseWriter, ctx context.Context, tenantID uuid.UUID, clientID string) {
	// An app without entries and an app that does not exist both answer an
	// empty list: the list names nothing about other tenants' apps either way,
	// and creating an entry tells a wrong client id (404).
	configs, err := h.clientIdpConfigSvc.List(ctx, tenantID, clientID)
	if err != nil {
		writeClientIdPStoreError(w, err)
		return
	}
	resp := make([]clientIdPConfigResponse, 0, len(configs))
	for _, cfg := range configs {
		resp = append(resp, toClientIdPConfigResponse(cfg))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configs": resp,
		"count":   len(resp),
	})
}

func (h *HTTPHandler) createClientIdPConfig(w http.ResponseWriter, r *http.Request, ctx context.Context, tenantID uuid.UUID, clientID string) {
	req, ok := decodeIdPUpsertRequest(w, r, true)
	if !ok {
		return
	}
	cfg, err := h.clientIdpConfigSvc.Create(ctx, tenantID, clientID, idpconfig.IdPType(req.IdPType), req.Name, string(req.ConfigJSON))
	if err != nil {
		writeClientIdPStoreError(w, err)
		return
	}
	if req.Enabled != nil && !*req.Enabled {
		cfg, err = h.clientIdpConfigSvc.Update(ctx, cfg.ID, cfg.Name, cfg.ConfigJSON, false)
		if err != nil {
			writeClientIdPStoreError(w, err)
			return
		}
	}
	slog.InfoContext(ctx, "client idp config created",
		"config_id", cfg.ID, "tenant_id", tenantID, "client_id", clientID, "idp_type", cfg.IdPType, "name", cfg.Name, "enabled", cfg.Enabled)
	writeJSON(w, http.StatusCreated, toClientIdPConfigResponse(cfg))
}

func (h *HTTPHandler) getClientIdPConfig(w http.ResponseWriter, ctx context.Context, id uuid.UUID) {
	cfg, err := h.clientIdpConfigSvc.Get(ctx, id)
	if err != nil {
		writeClientIdPStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toClientIdPConfigResponse(cfg))
}

func (h *HTTPHandler) updateClientIdPConfig(w http.ResponseWriter, r *http.Request, ctx context.Context, id uuid.UUID) {
	req, ok := decodeIdPUpsertRequest(w, r, false)
	if !ok {
		return
	}
	existing, err := h.clientIdpConfigSvc.Get(ctx, id)
	if err != nil {
		writeClientIdPStoreError(w, err)
		return
	}
	if req.IdPType != "" && req.IdPType != string(existing.IdPType) {
		writeJSONError(w, http.StatusBadRequest, "idp_type is immutable; delete and recreate the config")
		return
	}
	configJSON := existing.ConfigJSON // unchanged when the request omits config_json
	if len(req.ConfigJSON) > 0 {
		configJSON, err = mergeKeepSecretSentinel(existing.ConfigJSON, string(req.ConfigJSON))
		if err != nil {
			writeClientIdPStoreError(w, err)
			return
		}
	}
	name := req.Name
	if strings.TrimSpace(name) == "" {
		name = existing.Name
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	cfg, err := h.clientIdpConfigSvc.Update(ctx, id, name, configJSON, enabled)
	if err != nil {
		writeClientIdPStoreError(w, err)
		return
	}
	slog.InfoContext(ctx, "client idp config updated",
		"config_id", id, "tenant_id", cfg.TenantID, "client_id", cfg.ClientID, "name", cfg.Name, "enabled", enabled)
	writeJSON(w, http.StatusOK, toClientIdPConfigResponse(cfg))
}

func (h *HTTPHandler) deleteClientIdPConfig(w http.ResponseWriter, ctx context.Context, id uuid.UUID) {
	cfg, err := h.clientIdpConfigSvc.Get(ctx, id)
	if err != nil {
		writeClientIdPStoreError(w, err)
		return
	}
	if err := h.clientIdpConfigSvc.Delete(ctx, id); err != nil {
		writeClientIdPStoreError(w, err)
		return
	}
	slog.InfoContext(ctx, "client idp config deleted",
		"config_id", id, "tenant_id", cfg.TenantID, "client_id", cfg.ClientID, "name", cfg.Name)
	w.WriteHeader(http.StatusNoContent)
}

// toClientIdPConfigResponse masks the secrets of an app's connector, as
// toIdPConfigResponse does for the tenant's.
func toClientIdPConfigResponse(cfg *idpconfig.ClientIdPConfig) clientIdPConfigResponse {
	masked, stored, err := idpconfig.MaskSecrets(cfg.ConfigJSON)
	if err != nil {
		// Never fail a read because of a legacy value; show no secret fields.
		masked, stored = cfg.ConfigJSON, nil
	}
	resp := clientIdPConfigResponse{
		idpConfigResponse: idpConfigResponse{
			ID:            cfg.ID.String(),
			TenantID:      cfg.TenantID.String(),
			IdPType:       cfg.IdPType,
			Name:          cfg.Name,
			Enabled:       cfg.Enabled,
			ConfigJSON:    json.RawMessage(masked),
			HasSecrets:    len(stored) > 0,
			SecretsStored: stored,
		},
		ClientID: cfg.ClientID,
	}
	if !cfg.CreatedAt.IsZero() {
		resp.CreatedAt = cfg.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !cfg.UpdatedAt.IsZero() {
		resp.UpdatedAt = cfg.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return resp
}

// writeClientIdPStoreError adds the app-level case to the tenant's mapping.
func writeClientIdPStoreError(w http.ResponseWriter, err error) {
	if errors.Is(err, idpconfig.ErrClientNotFound) {
		writeJSONError(w, http.StatusNotFound, "client not found in this tenant")
		return
	}
	writeIdPStoreError(w, err)
}
