package domain

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// reverseDNSScheme matches a private-use URI scheme written in reverse domain
// name notation, as RFC 8252 Appendix B.1 asks of native apps: the scheme is a
// domain the app publisher controls, written back to front and lower-cased
// (com.example.app, dev.ggid.web). It needs at least two dot-separated labels,
// each starting with a letter or digit, which keeps out bare words (myapp)
// that any app on a device could claim as its own.
var reverseDNSScheme = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9][a-z0-9-]*)+$`)

// ValidateRedirectURI checks one redirect URI that is about to be registered
// on a client.
//
// http and https URIs are accepted as before. Any other scheme is a native
// app's private-use URI (RFC 8252 §7.1). Such a URI is well-formed when its
// scheme is in the reverse-DNS form above, it has no fragment (RFC 6749
// §3.1.2) and no userinfo, and it is already canonical - parsing it and
// serializing it again gives back the very same string, so that the
// byte-for-byte comparison made at the authorize endpoint cannot see two
// spellings of one URI. A well-formed one is reported with privateUse=true
// and no error; the caller then applies the rule that depends on the client,
// namely that only a public client may keep it.
func ValidateRedirectURI(uri string) (privateUse bool, err error) {
	u, err := url.Parse(uri)
	if err != nil {
		return false, errHTTPOnly(uri)
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return false, nil
	}
	if !reverseDNSScheme.MatchString(u.Scheme) {
		return false, errHTTPOnly(uri)
	}
	if strings.Contains(uri, "#") || u.User != nil || u.String() != uri {
		return false, fmt.Errorf("redirect_uri with a private-use scheme must be a canonical URI without fragment or userinfo: %s", uri)
	}
	return true, nil
}

// errHTTPOnly is the registration error for every scheme that is neither
// web nor a well-formed private-use scheme (javascript:, data:, file:, ...).
func errHTTPOnly(uri string) error {
	return fmt.Errorf("redirect_uri must use http or https scheme: %s", uri)
}
