package server

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Connectors per app (docs/design/social-connectors-per-app.md).
//
// A sign-in that names an app (its OAuth client_id) uses the connector the
// app owns for the provider when it has one, and the tenant's otherwise, as
// every sign-in did before. An entry the app owns that is switched off means
// the provider is not offered to that app.

// socialConfigScope says which configuration a sign-in resolved to.
type socialConfigScope uint8

const (
	// socialScopeTenant is the tenant's connector (tenant_idp_configs): what
	// every sign-in used before connectors per app, and what an app that owns
	// no entry for the provider still uses. It is the zero value, so a state
	// that says nothing about it means the tenant's.
	socialScopeTenant socialConfigScope = iota
	// socialScopeClient is the connector the app owns (client_idp_configs).
	socialScopeClient
)

func (s socialConfigScope) String() string {
	if s == socialScopeClient {
		return "client"
	}
	return "tenant"
}

// errSocialProviderOffForClient is for an app that owns an entry for the
// provider which is switched off. It is a kind of "not configured" (the paths
// that already tell that apart from other failures keep doing so), and one
// the answer can name more precisely.
var errSocialProviderOffForClient = fmt.Errorf("%w: switched off for this client", errSocialProviderNotConfigured)

// loadClientSocialConfig reads the connector the app owns for the provider.
//
// found is false when the app owns no entry: the caller falls back to the
// tenant's. found with a nil config is an entry that is switched off: the
// provider is not offered to the app, and nothing is fallen back to. Any
// other error is a connector that cannot be used (unreadable, a secret that
// cannot be unsealed); it is reported, not fallen back from, because signing
// in through other credentials than the ones chosen for the app is worse
// than failing.
func (h *Handler) loadClientSocialConfig(ctx context.Context, tenantID uuid.UUID, clientID, provider string) (cfg *socialLoginConfig, found bool, err error) {
	if clientID == "" {
		return nil, false, nil
	}
	if h.clientSocialConfigLoader != nil {
		return h.clientSocialConfigLoader(ctx, tenantID, clientID, provider)
	}
	if h.pool == nil {
		// No database (a dev instance): no app owns anything.
		return nil, false, nil
	}

	var configJSON string
	var enabled bool
	err = h.pool.QueryRow(ctx,
		`SELECT COALESCE(config_json::text, '{}'), COALESCE(enabled, true)
		 FROM client_idp_configs
		 WHERE tenant_id = $1 AND client_id = $2 AND name = $3 AND idp_type = 'oidc'`,
		tenantID, clientID, provider).Scan(&configJSON, &enabled)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, fmt.Errorf("load the app's %q connector for client %q: %w", provider, clientID, err)
	}
	if !enabled {
		return nil, true, nil
	}

	var c socialLoginConfig
	if err := json.Unmarshal([]byte(configJSON), &c); err != nil {
		return nil, true, fmt.Errorf("invalid config JSON for the app's %q connector: %w", provider, err)
	}
	// Sealed by the identity service, as the tenant's are.
	if err := unsealClientSecret(&c); err != nil {
		return nil, true, fmt.Errorf("unseal secrets for the app's %q connector: %w", provider, err)
	}
	return &c, true, nil
}

// resolveSocialConfig applies the rule: the connector the app owns for the
// provider when it has one, else the tenant's. clientID is empty for a
// sign-in that names no app.
func (h *Handler) resolveSocialConfig(ctx context.Context, tenantID uuid.UUID, clientID, provider string) (*socialLoginConfig, socialConfigScope, error) {
	if clientID != "" {
		cfg, found, err := h.loadClientSocialConfig(ctx, tenantID, clientID, provider)
		if err != nil {
			return nil, socialScopeClient, err
		}
		if found {
			if cfg == nil {
				return nil, socialScopeClient, fmt.Errorf("%w: %q", errSocialProviderOffForClient, provider)
			}
			return cfg, socialScopeClient, nil
		}
	}
	cfg, err := h.loadSocialConfig(ctx, tenantID, provider)
	return cfg, socialScopeTenant, err
}

// loadSocialConfigAt reads the connector of a given scope. The callback uses
// it with the scope the start recorded: the code the provider issued was for
// that connector's client, so an app's entry deleted in the meantime is "not
// configured", never a switch to the tenant's credentials.
func (h *Handler) loadSocialConfigAt(ctx context.Context, tenantID uuid.UUID, clientID, provider string, scope socialConfigScope) (*socialLoginConfig, error) {
	if scope != socialScopeClient {
		return h.loadSocialConfig(ctx, tenantID, provider)
	}
	cfg, found, err := h.loadClientSocialConfig(ctx, tenantID, clientID, provider)
	if err != nil {
		return nil, err
	}
	if !found || cfg == nil {
		return nil, fmt.Errorf("%w: the app's %q connector is gone or switched off", errSocialProviderNotConfigured, provider)
	}
	return cfg, nil
}

// oauthClientID is the app a sign-in names, or empty for the legacy flow.
func (st *socialState) oauthClientID() string {
	if st == nil || st.OAuth == nil {
		return ""
	}
	return st.OAuth.ClientID
}

// appleNotConfiguredMessage names the level the Apple connector was looked
// for at, for the proof of an account deletion.
func appleNotConfiguredMessage(scope socialConfigScope) string {
	if scope == socialScopeClient {
		return "Sign in with Apple is not configured for this app"
	}
	return "Sign in with Apple is not configured for this tenant"
}

// writeSocialConfigErrorAt answers a connector that could not be loaded,
// naming the level it was looked for at: the tenant's connector is "not
// configured for this tenant", the app's own "for this app".
func writeSocialConfigErrorAt(w http.ResponseWriter, provider string, err error, scope socialConfigScope) {
	if scope == socialScopeTenant {
		writeSocialConfigError(w, provider, err)
		return
	}
	switch {
	case stderrors.Is(err, errSocialProviderOffForClient):
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": fmt.Sprintf("social provider %q is switched off for this app", provider),
		})
	case stderrors.Is(err, errSocialProviderNotConfigured):
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": fmt.Sprintf("social provider %q is not configured for this app", provider),
		})
	default:
		slog.Error("social login: load the app's config", "provider", provider, "err", err)
		writeError(w, http.StatusServiceUnavailable, "social login temporarily unavailable")
	}
}
