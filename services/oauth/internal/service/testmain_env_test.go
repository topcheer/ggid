package service

import (
	"os"
	"testing"
)

// TestMain marks the whole package as running under the test environment.
// (#223 R89) grant_password's MFA COUNT fails closed on DB errors unless
// GGID_ENV is explicitly test/dev; the service unit tests drive the grant
// with fake pools whose QueryRow errors surface exactly that path, so the
// package must declare itself test-env like every other GGID_ENV consumer
// (internal_auth, totp) expects.
func TestMain(m *testing.M) {
	os.Setenv("GGID_ENV", "test")
	os.Exit(m.Run())
}
