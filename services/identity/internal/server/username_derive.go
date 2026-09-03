package server

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// deriveUsernameFromEmail (#255 R103) builds a charset-safe username from an
// email's local part (full emails are rejected by the CreateUser charset
// rule to keep the username namespace distinct from email/phone). Shared by
// the JIT fallback and CIAM self-registration.
func deriveUsernameFromEmail(email string) string {
	local := email
	if i := strings.Index(local, "@"); i > 0 {
		local = local[:i]
	}
	local = strings.ToLower(strings.TrimSpace(local))
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return -1
	}, local)
	if safe == "" {
		safe = "user"
	}
	return safe
}

// deriveUsernameWithCollisionSuffix appends a short deterministic hash of the
// email when the derived username is already taken.
func deriveUsernameWithCollisionSuffix(email string, taken bool) string {
	u := deriveUsernameFromEmail(email)
	if taken {
		sum := sha256.Sum256([]byte(email))
		u = fmt.Sprintf("%s-%x", u, sum[:3])
	}
	return u
}
