package server

import (
	"fmt"

	"github.com/ggid/ggid/services/oauth/internal/domain"
)

// checkClientRedirectURI applies domain.ValidateRedirectURI for one client.
// A private-use URI - the callback of a native app, RFC 8252 §7.1 - is kept
// only by a public client. Public clients are held to PKCE on the authorize
// and token endpoints, so the code sent to such a URI is of no use to
// another app that claimed the same scheme.
func checkClientRedirectURI(uri string, public bool) error {
	privateUse, err := domain.ValidateRedirectURI(uri)
	if err != nil {
		return err
	}
	if privateUse && !public {
		return errPrivateUsePublicOnly(uri)
	}
	return nil
}

func errPrivateUsePublicOnly(uri string) error {
	return fmt.Errorf("redirect_uri with a private-use scheme is allowed for public clients only: %s", uri)
}
