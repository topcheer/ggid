package middleware

// (#698 R69) security consent must not key on GIN_MODE (gin's logging knob):
// a routine GIN_MODE=debug used to silently unlock credentialed localhost
// CORS in production. Pins the #687 canon instead.

import (
	"os"
	"testing"
)

func withEnvs(t *testing.T, kv map[string]string, fn func()) {
	t.Helper()
	saved := map[string]string{}
	for k := range kv {
		saved[k] = os.Getenv(k)
		os.Setenv(k, kv[k])
	}
	defer func() {
		for k, v := range saved {
			os.Setenv(k, v)
		}
	}()
	fn()
}

func TestIsDevMode_GINModeIsNotConsent_R69(t *testing.T) {
	withEnvs(t, map[string]string{"GIN_MODE": "debug", "GGID_ENV": "", "DEV_MODE": "", "GGID_DEV_MODE": ""}, func() {
		if isDevMode() {
			t.Fatal("GIN_MODE=debug must NOT be security consent")
		}
	})
	for _, c := range []struct{ k, v string }{
		{"GGID_ENV", "dev"}, {"GGID_ENV", "test"}, {"DEV_MODE", "true"}, {"GGID_DEV_MODE", "true"},
	} {
		withEnvs(t, map[string]string{"GIN_MODE": "release", "GGID_ENV": "", "DEV_MODE": "", "GGID_DEV_MODE": "", c.k: c.v}, func() {
			if !isDevMode() {
				t.Fatalf("%s=%s should be explicit dev consent", c.k, c.v)
			}
		})
	}
}
