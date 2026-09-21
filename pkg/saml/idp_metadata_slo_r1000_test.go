package saml

import (
	"strings"
	"testing"
)

// (#1000 R77) SLOURL left empty must omit SingleLogoutService entirely:
// advertising a logout endpoint whose handler only fabricated a success
// confirmation gave federated SPs a false logout contract. Non-empty SLOURL
// keeps rendering (covered by TestGenerateIdPMetadata in idp_test.go).
func TestGenerateIdPMetadata_EmptySLOURL_R1000(t *testing.T) {
	idp := &IdentityProvider{
		EntityID: "https://ggid.example.com/saml/idp/metadata",
		SSOURL:   "https://ggid.example.com/saml/idp/sso",
	}
	meta, err := idp.GenerateIdPMetadata()
	if err != nil {
		t.Fatalf("GenerateIdPMetadata: %v", err)
	}
	metaStr := string(meta)
	if strings.Contains(metaStr, "SingleLogoutService") {
		t.Error("empty SLOURL must not render SingleLogoutService")
	}
	if !strings.Contains(metaStr, "SingleSignOnService") {
		t.Error("SSO service descriptors must stay rendered")
	}
}
