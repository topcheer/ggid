package social

import (
	"context"
	"errors"
)

// Tokens are the tokens a provider's token endpoint issued for one exchange.
//
// Sign in with Apple is the only connector that hands them out, and for one
// reason: its refresh token is what takes the person's authorization back
// when the account is deleted (TokenRevoker). Nothing stores them. A caller
// uses the refresh token in the request it was issued in, and lets it go.
type Tokens struct {
	// RefreshToken is a credential: it is never serialized (json:"-"), and
	// must not be logged.
	RefreshToken string `json:"-"`
}

// NativeCodeTokens is a native sign-in connector that also returns the
// tokens of the exchange (see Tokens for why). It is optional: a caller asks
// for it, and a connector that does not hand out its tokens is used through
// NativeCodeConnector alone.
type NativeCodeTokens interface {
	NativeCodeConnector

	// HandleNativeCodeWithTokens is HandleNativeCode, and the tokens of the
	// exchange as well. They are nil when the provider issued none.
	HandleNativeCodeWithTokens(ctx context.Context, code, appID, userJSON string) (*UserInfo, *Tokens, error)
}

// TokenRevoker is a connector that can take back what it issued to one
// person for one of its clients.
type TokenRevoker interface {
	// RevokeRefreshToken asks the provider to revoke the authorization the
	// refresh token stands for. clientID is the provider's client the token
	// was issued to (Apple: the Services ID, or the App ID of a native
	// sign-in).
	//
	// It answers ErrRevokeRejected when the provider refused for a reason a
	// retry cannot change. A token the provider no longer knows is not an
	// error: nothing behind it is left to revoke. Any other error is worth
	// another try.
	RevokeRefreshToken(ctx context.Context, refreshToken, clientID string) error
}

// ErrRevokeRejected is a provider refusing, for good, to revoke a token: its
// client is not recognised, or the request is malformed. Retrying the same
// request is pointless.
var ErrRevokeRejected = errors.New("social: the provider refused to revoke the token")
