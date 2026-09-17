package service

// (#858 R60) companion pin: the tenant_branding column set. Both ciam
// (custom_domain) and audit's UpsertBranding (custom_domain+css) write this
// table; if the DDL drops either column again, every one of those INSERTs
// 42703s on a migration-first database. Verified end-to-end by the docker
// replay of migration 075; this pin guards the Go-side DDL from re-drifting.

import (
	"strings"
	"testing"
)

func TestBrandingTableDDL_ColumnSetPinned_R858(t *testing.T) {
	for _, col := range []string{"custom_domain", "css", "logo_url", "primary_color", "config", "updated_at"} {
		if !strings.Contains(brandingTableDDL, col) {
			t.Errorf("brandingTableDDL lost column %q - ciam/audit writers will 42703", col)
		}
	}
	if !strings.Contains(brandingTableDDL, "tenant_branding_tenant_id_key") {
		t.Error("brandingTableDDL lost the tenant_id unique index")
	}
}
