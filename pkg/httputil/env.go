package httputil

import (
	"log"
	"os"
	"sync"
)

var legacyTenantEnvOnce sync.Once

// DefaultTenantIDFromEnv resolves the configured default tenant ID from the
// canonical GGID_DEFAULT_TENANT_ID env var, falling back to the legacy
// GGID_TENANT_ID and DEFAULT_TENANT_ID names. (#517 R301) the gateway
// exposed only the canonical name while every backend honored a different
// one, so the gateway-documented knob was dead for all backends. A legacy
// hit logs a one-time deprecation notice naming the var to migrate.
// Returns "" when nothing is set; callers keep their own unset semantics.
func DefaultTenantIDFromEnv() string {
	if v := os.Getenv("GGID_DEFAULT_TENANT_ID"); v != "" {
		return v
	}
	for _, legacy := range [...]string{"GGID_TENANT_ID", "DEFAULT_TENANT_ID"} {
		if v := os.Getenv(legacy); v != "" {
			legacyTenantEnvOnce.Do(func() {
				log.Printf("[deprecated] env %s is superseded by GGID_DEFAULT_TENANT_ID; please migrate", legacy)
			})
			return v
		}
	}
	return ""
}
