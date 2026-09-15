package truststore

// (R488 sa-70 #741) AddCA must reject leaf / non-CA certificates: a leaf
// in the trust-anchor store degrades TLS/SCEP verification semantics.

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func TestAddCA_RejectsNonCA_R488(t *testing.T) {
	s := NewMemoryStore()

	// A leaf certificate: GenerateSelfSignedCert emits server-auth leaves.
	leafPEM, _, _, err := GenerateSelfSignedCert("leaf.example.com")
	if err != nil {
		t.Fatalf("GenerateSelfSignedCert: %v", err)
	}
	if _, err := s.AddCA("leaf", leafPEM, "test"); err == nil {
		t.Error("AddCA must reject a leaf (non-CA) certificate")
	}

	// Control: a proper self-signed CA is still accepted.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(7),
		Subject:               pkix.Name{CommonName: "real-ca.example.com"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if _, err := s.AddCA("real-ca", caPEM, "test"); err != nil {
		t.Errorf("AddCA must accept a proper CA certificate: %v", err)
	}
}
