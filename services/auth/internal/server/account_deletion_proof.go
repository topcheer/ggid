package server

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ggid/ggid/pkg/crypto"
	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/social"
)

// The proof of an account deletion for an account that has no password.
//
// handleAccountDeletion asks for the account's password. An account that a
// social sign-in made has none, and the app stores still require the app to
// offer the deletion (App Store guideline 5.1.1(v)). The person then proves
// they are the account's owner the way they signed in: the app shows the
// provider's sign-in sheet once more and posts the authorization code it
// returned with the deletion request.

// proveAccountDeletionWithPassword checks the password offered as the proof of
// an account deletion.
//
// notSet reports an account that has no enabled password credential - a
// social sign-in made it - for which no password can ever verify: the caller
// says so, instead of asking for the password again. Anything else that keeps
// the stored hash from being read or checked verifies nothing, as before.
func (h *Handler) proveAccountDeletionWithPassword(ctx context.Context, userID, password string) (verified, notSet bool) {
	userUUID, err := uuid.Parse(userID)
	if err != nil || h.pool == nil {
		return false, false
	}
	// (#215 R84) native UUID binding - column-side ::text cast seq-scanned.
	var storedHash string
	err = h.pool.QueryRow(ctx,
		`SELECT c.secret FROM credentials c
		 JOIN users u ON u.id = $1 AND u.tenant_id = c.tenant_id
		 WHERE c.identifier = u.username AND c.type = 'password' AND c.enabled = true`,
		userUUID).Scan(&storedHash)
	if stderrors.Is(err, pgx.ErrNoRows) || (err == nil && storedHash == "") {
		return false, true
	}
	if err != nil {
		return false, false
	}
	match, _ := crypto.VerifyPassword(password, storedHash)
	return match, false
}

// accountIsAnonymous reports whether the account is a live anonymous device
// user of the tenant (R279): the one account whose deletion is proven by the
// bearer alone (handleAccountDeletion). It has no password and no provider
// identity to prove with; its session is what the gateway checked. False
// without a database, or when the row cannot be read: the caller then asks
// for the ordinary proof, as for any account.
func (h *Handler) accountIsAnonymous(ctx context.Context, userID, tenantID string) bool {
	user, uerr := uuid.Parse(userID)
	tenant, terr := uuid.Parse(tenantID)
	if uerr != nil || terr != nil {
		return false
	}
	if h.accountAnonymous != nil {
		return h.accountAnonymous(ctx, user, tenant)
	}
	if h.pool == nil {
		return false
	}
	tx, err := h.beginTenantTx(ctx, tenant)
	if err != nil {
		slog.Warn("Account deletion: read the account", "err", err)
		return false
	}
	defer tx.Rollback(ctx)
	var anonymous bool
	err = tx.QueryRow(ctx,
		`SELECT is_anonymous FROM users WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL`,
		user, tenant).Scan(&anonymous)
	if err != nil && !stderrors.Is(err, pgx.ErrNoRows) {
		slog.Warn("Account deletion: read the account", "err", err)
		return false
	}
	return err == nil && anonymous
}

// writeDeletionError answers handleAccountDeletion with the service's usual
// envelope and, beside it, a stable error_code. The envelope's own code is
// the generic name of the HTTP status, which cannot tell an app whether to
// ask for the password again or to show the provider's sheet again.
func writeDeletionError(w http.ResponseWriter, status int, errorCode, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error     ggiderrors.APIError `json:"error"`
		ErrorCode string              `json:"error_code"`
	}{Error: ggiderrors.APIError{Code: httpStatusToCode(status), Message: msg}, ErrorCode: errorCode})
}

// accountDeletionProofError is why the proof did not establish the account's
// owner, with the answer to give. Every other error is a failure of this
// side.
type accountDeletionProofError struct {
	Status  int
	Code    string
	Message string
	Err     error
}

func (e *accountDeletionProofError) Error() string { return e.Message }

func (e *accountDeletionProofError) Unwrap() error { return e.Err }

// appleDeletionProof is the Sign in with Apple proof of one deletion request.
type appleDeletionProof struct {
	UserID   string // the gateway's X-User-ID: the account to delete
	TenantID string
	// ClientID is the app's OAuth client. It names the Apple client the code
	// is exchanged for; the request itself never says which one.
	ClientID string
	// Code is the authorization code of the sign-in sheet, shown again for
	// this request.
	Code string
}

// appleDeletionGrant is what the proof of a deletion holds of the person's
// Sign in with Apple authorization: the Apple client the code was issued
// for, and the refresh token of the exchange, which is what takes that
// authorization back. It lives for the request; the token is never stored.
type appleDeletionGrant struct {
	appID   string
	revoker social.TokenRevoker
	tokens  *social.Tokens
}

// canRevoke reports whether the grant holds what an authorization is taken
// back with.
func (g *appleDeletionGrant) canRevoke() bool {
	return g != nil && g.revoker != nil && g.tokens != nil && g.tokens.RefreshToken != ""
}

// proveAccountDeletionWithApple exchanges the code and establishes that the
// Apple identity it belongs to is the user's own. What the exchange issued
// for taking that authorization back goes with the answer
// (appleDeletionGrant); nothing is done with it here.
func (h *Handler) proveAccountDeletionWithApple(ctx context.Context, p appleDeletionProof) (*appleDeletionGrant, error) {
	tenantID, terr := uuid.Parse(p.TenantID)
	userID, uerr := uuid.Parse(p.UserID)
	if terr != nil || uerr != nil {
		return nil, &accountDeletionProofError{Status: http.StatusBadRequest, Code: "invalid_request",
			Message: "account context required"}
	}
	if strings.TrimSpace(p.ClientID) == "" {
		return nil, &accountDeletionProofError{Status: http.StatusBadRequest, Code: "invalid_request",
			Message: "client_id is required with apple_code"}
	}

	// The app's own Apple connector when it has one, else the tenant's
	// (social_client_config.go).
	cfg, scope, err := h.resolveSocialConfig(ctx, tenantID, p.ClientID, "apple")
	if err != nil {
		proof := &accountDeletionProofError{
			Status: http.StatusServiceUnavailable, Code: "server_error",
			Message: "sign-in provider temporarily unavailable", Err: err,
		}
		if stderrors.Is(err, errSocialProviderNotConfigured) {
			proof.Status, proof.Code, proof.Message =
				http.StatusForbidden, "native_not_enabled", appleNotConfiguredMessage(scope)
		}
		return nil, proof
	}
	appID := strings.TrimSpace(cfg.NativeApps[p.ClientID])
	if appID == "" {
		return nil, &accountDeletionProofError{Status: http.StatusForbidden, Code: "native_not_enabled",
			Message: "native sign-in is not enabled for this client"}
	}
	connector, err := h.newSocialConnector("apple", cfg)
	if err != nil {
		return nil, &accountDeletionProofError{Status: http.StatusServiceUnavailable, Code: "server_error",
			Message: "sign-in provider temporarily unavailable", Err: err}
	}
	native, ok := connector.(social.NativeCodeConnector)
	if !ok {
		return nil, &accountDeletionProofError{Status: http.StatusBadRequest, Code: "invalid_request",
			Message: "this provider has no native sign-in"}
	}

	// A connector that hands out its tokens (social.NativeCodeTokens) is asked
	// for them: the refresh token is what takes the authorization back once the
	// proof has established the owner. One that does not is used as before.
	var tokens *social.Tokens
	var info *social.UserInfo
	if withTokens, ok := connector.(social.NativeCodeTokens); ok {
		info, tokens, err = withTokens.HandleNativeCodeWithTokens(ctx, p.Code, appID, "")
	} else {
		info, err = native.HandleNativeCode(ctx, p.Code, appID, "")
	}
	if err != nil {
		if stderrors.Is(err, social.ErrCodeRejected) {
			return nil, &accountDeletionProofError{Status: http.StatusBadRequest, Code: "invalid_code",
				Message: "the authorization code was rejected"}
		}
		return nil, fmt.Errorf("exchange the authorization code: %w", err)
	}

	belongs, err := h.appleIdentityBelongsToUser(ctx, tenantID, userID, info)
	if err != nil {
		return nil, fmt.Errorf("check whose identity it is: %w", err)
	}
	if !belongs {
		return nil, &accountDeletionProofError{Status: http.StatusUnauthorized, Code: "apple_verification_failed",
			Message: "the Apple Account does not belong to this account"}
	}
	var revoker social.TokenRevoker
	if r, ok := connector.(social.TokenRevoker); ok {
		revoker = r
	}
	return &appleDeletionGrant{appID: appID, revoker: revoker, tokens: tokens}, nil
}

// appleIdentityBelongsToUser reports whether a freshly verified Apple
// identity is the user's own: it is linked to the account, or it carries the
// account's verified address. The address rule is the one that matches a
// social sign-in to an account (resolveSocialUser): Apple gives the same
// person different identifiers for its web client and for an app's.
func (h *Handler) appleIdentityBelongsToUser(ctx context.Context, tenantID, userID uuid.UUID, info *social.UserInfo) (bool, error) {
	if h.socialIdentityOwner != nil {
		return h.socialIdentityOwner(ctx, tenantID, userID, info)
	}
	tx, err := h.beginTenantTx(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var belongs bool
	err = tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM user_external_identities
		 WHERE provider = $1 AND external_id = $2 AND user_id = $3)`,
		info.Provider, info.ExternalID, userID).Scan(&belongs)
	if err != nil {
		return false, fmt.Errorf("look up the linked identity: %w", err)
	}
	if belongs || info.Email == "" || !info.EmailVerified {
		return belongs, nil
	}
	err = tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM users
		 WHERE id = $1 AND tenant_id = $2 AND lower(email) = lower($3)
		 AND email_verified AND deleted_at IS NULL)`,
		userID, tenantID, info.Email).Scan(&belongs)
	if err != nil {
		return false, fmt.Errorf("look up the verified address: %w", err)
	}
	return belongs, nil
}
