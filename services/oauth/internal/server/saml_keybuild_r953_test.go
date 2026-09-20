package server

// (#953 R57) SAML IdP signing-key resolution must happen ONCE per process,
// not per request. Previously every /saml/idp/* request ran buildIdP ->
// loadSAMLSigningKey (file reads + sys_config DB round trip; on the degraded
// pool==nil path an RSA-2048 keygen under samlKeyMu), wedging all SAML
// traffic behind the cold-start lock. These legs pin the once-provider.

import (
	"sync"
	"testing"

	"github.com/ggid/ggid/pkg/saml"
	"github.com/ggid/ggid/services/oauth/internal/conf"
)

// Sequential calls must hand back the SAME IdP instance (key resolved once).
func TestSAMLIdPResolvedOnce_r953(t *testing.T) {
	p := cachedSAMLIdP(&conf.Config{}, nil) // nil pool = ephemeral keygen path (worst case)
	a := p()
	b := p()
	if a == nil || b == nil {
		t.Fatal("cachedSAMLIdP returned nil IdP")
	}
	if a != b {
		t.Fatal("cachedSAMLIdP resolved the signing key twice: sequential calls returned different IdP instances")
	}
	if a.PrivateKey == nil {
		t.Fatal("cached IdP has no signing key")
	}
	if len(a.Certificate) == 0 {
		t.Fatal("cached IdP has no certificate")
	}
}

// Concurrent cold-start callers must all observe the single winner instance.
func TestSAMLIdPConcurrentSingleResolution_r953(t *testing.T) {
	p := cachedSAMLIdP(&conf.Config{}, nil)
	const n = 8
	idps := make([]*saml.IdentityProvider, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			idps[i] = p()
		}(i)
	}
	wg.Wait()
	for i := 1; i < n; i++ {
		if idps[i] != idps[0] {
			t.Fatalf("concurrent caller %d got a different IdP instance: signing key minted more than once", i)
		}
	}
}
