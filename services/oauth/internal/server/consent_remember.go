package server

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/ggid/ggid/services/oauth/internal/service"
)

// Remembered consent (OIDC Core §13 + RFC 6749 §4.1.2.1 "prompt=consent").
//
// /oauth/authorize asks for consent whenever a request carries a non-basic
// scope and no signed one-time consent token is presented. Before asking, it
// consults the persisted grant for the authenticated (tenant, user, client):
// when that grant already covers every scope the request will actually be
// granted, the request continues exactly as if a valid consent token had been
// presented. prompt=consent always re-asks.
//
// consentStoreVar is the package-level seam (same pattern as mapRepoVar /
// consentHistoryPool). It is set once at startup when a DB pool exists; nil
// means "no store" and the handler behaves exactly as before: always ask.
var consentStoreVar service.ConsentStore

// consentGrantCovers reports whether the remembered grant for the
// authenticated (tenant, user, client) covers every scope the request would
// actually be granted. requested must already be reduced to the grantable
// subset (service.GrantedConsentScopes) so privileged or unregistered scopes
// the token never carries cannot force a consent prompt forever.
//
// Errors are returned (never swallowed here) so the caller fails safe - ask
// for consent - while logging the failure.
func consentGrantCovers(ctx context.Context, tenantID, userID uuid.UUID, clientID string, requested []string) (bool, error) {
	store := consentStoreVar
	if store == nil || len(requested) == 0 {
		return false, nil
	}
	rec, err := store.Get(ctx, tenantID, userID, clientID)
	if err != nil {
		return false, err
	}
	if rec == nil {
		return false, nil
	}
	return service.ConsentCoversScopes(rec.Scopes, requested), nil
}

// rememberConsentGrant persists the scopes the user just approved (union with
// the existing grant) once the signed consent token validated against exactly
// this client/user/scope - i.e. at the moment the authorization code is
// issued. Best-effort: a store failure only logs, the approval still
// proceeds (the user is simply asked again next time).
func rememberConsentGrant(ctx context.Context, tenantID, userID uuid.UUID, clientID string, granted []string) {
	store := consentStoreVar
	if store == nil || len(granted) == 0 {
		return
	}
	rec := &service.ConsentRecord{TenantID: tenantID, UserID: userID, ClientID: clientID, Scopes: granted}
	if err := store.Save(ctx, rec); err != nil {
		slog.Warn("consent grant not remembered (store save failed); approval proceeds",
			"error", err, "tenant_id", tenantID, "user_id", userID, "client_id", clientID, "scopes", granted)
	}
}
