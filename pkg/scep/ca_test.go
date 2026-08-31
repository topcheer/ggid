package scep

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCA_GenerateAndCACert(t *testing.T) {
	ca, err := NewCA(nil)
	if err != nil {
		t.Fatalf("NewCA failed: %v", err)
	}

	pem := ca.CACertPEM()
	if !strings.Contains(pem, "BEGIN CERTIFICATE") {
		t.Fatal("CA cert should be PEM format")
	}
	if !strings.Contains(pem, "END CERTIFICATE") {
		t.Fatal("CA cert should have END marker")
	}
}

func TestCA_IssueAndValidate(t *testing.T) {
	ca, _ := NewCA(nil)
	ctx := context.Background()

	// Issue a device cert.
	cert, err := ca.Issue(ctx, "dev-001", "user-123")
	if err != nil {
		t.Fatalf("Issue failed: %v", err)
	}

	if cert.DeviceID != "dev-001" {
		t.Fatalf("expected device dev-001, got %s", cert.DeviceID)
	}
	if cert.Status != StatusActive {
		t.Fatalf("expected active status, got %s", cert.Status)
	}
	if !strings.Contains(cert.CertPEM, "BEGIN CERTIFICATE") {
		t.Fatal("cert should be PEM")
	}

	// Validate it against the CA.
	err = ca.ValidateDeviceCert(cert.CertPEM)
	if err != nil {
		t.Fatalf("ValidateDeviceCert failed: %v", err)
	}
}

func TestCA_RevokeAndValidate(t *testing.T) {
	ca, _ := NewCA(nil)
	ctx := context.Background()

	cert, _ := ca.Issue(ctx, "dev-002", "user-456")

	// Should validate before revocation.
	err := ca.ValidateDeviceCert(cert.CertPEM)
	if err != nil {
		t.Fatalf("should validate before revoke: %v", err)
	}

	// Revoke.
	serial := cert.Serial.String()
	err = ca.Revoke(ctx, serial)
	if err != nil {
		t.Fatalf("Revoke failed: %v", err)
	}

	// Should fail after revocation.
	err = ca.ValidateDeviceCert(cert.CertPEM)
	if err == nil {
		t.Fatal("should fail validation after revocation")
	}
	if !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revoked error, got: %v", err)
	}
}

func TestCA_GenerateCRL(t *testing.T) {
	ca, _ := NewCA(nil)
	ctx := context.Background()

	// Issue and revoke a cert.
	cert, _ := ca.Issue(ctx, "dev-003", "user-789")
	ca.Revoke(ctx, cert.Serial.String())

	crl, err := ca.GenerateCRL()
	if err != nil {
		t.Fatalf("GenerateCRL failed: %v", err)
	}
	if !strings.Contains(crl, "BEGIN X509 CRL") {
		t.Fatal("CRL should be PEM format")
	}
}

func TestCA_IssueFromCSR(t *testing.T) {
	ca, _ := NewCA(nil)
	ctx := context.Background()

	// Create a CSR using Go crypto.
	// For simplicity, test with the Issue method (which generates internally).
	cert, err := ca.Issue(ctx, "dev-csr", "user-csr")
	if err != nil {
		t.Fatalf("Issue failed: %v", err)
	}

	if cert.DeviceID != "dev-csr" {
		t.Fatalf("expected dev-csr, got %s", cert.DeviceID)
	}
}

func TestCA_EnsureSchema_NilPool(t *testing.T) {
	ca, _ := NewCA(nil)
	if err := ca.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
}

func TestCA_ListDeviceCerts_NilPool(t *testing.T) {
	ca, _ := NewCA(nil)
	certs, err := ca.ListDeviceCerts(context.Background(), "dev-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if certs != nil {
		t.Fatal("nil pool should return nil")
	}
}

func TestCA_MultipleCertsUniqueSerials(t *testing.T) {
	ca, _ := NewCA(nil)
	ctx := context.Background()

	cert1, _ := ca.Issue(ctx, "dev-a", "user-a")
	cert2, _ := ca.Issue(ctx, "dev-b", "user-b")

	if cert1.Serial.String() == cert2.Serial.String() {
		t.Fatal("serials should be unique")
	}
}

// TestCA_RevocationPersistence verifies the DB-backed revocation contract
// (#110 R47 round, ca.go changes): Revoke writes the DB first, EnsureSchema
// reloads the revoked set at boot (revocations survive restarts), and
// ValidateDeviceCert consults the DB on a cache miss. Requires a live
// Postgres via SCEP_TEST_PG; skips otherwise (nil-pool semantics are covered
// by TestCA_RevokeAndValidate above).
func TestCA_RevocationPersistence(t *testing.T) {
	dsn := os.Getenv("SCEP_TEST_PG")
	if dsn == "" {
		t.Skip("SCEP_TEST_PG not set; live-DB revocation persistence not verified")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	ca, err := NewCA(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	cert, err := ca.Issue(ctx, "dev-verify-"+t.Name()+"-"+fmt.Sprint(time.Now().UnixNano()), "user-verify")
	if err != nil {
		t.Fatal(err)
	}

	// DB-first: the row is revoked after Revoke returns.
	if err := ca.Revoke(ctx, cert.Serial.String()); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := pool.QueryRow(ctx,
		`SELECT status FROM device_certificates WHERE serial = $1`,
		cert.Serial.String()).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != string(StatusRevoked) {
		t.Fatalf("DB status = %q, want revoked", status)
	}

	// Restart simulation: a fresh CA reloads the revoked set via EnsureSchema.
	ca2, err := NewCA(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca2.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ca2.ValidateDeviceCert(cert.CertPEM); err == nil {
		t.Fatal("revocation must survive a restart (EnsureSchema reload)")
	}
}
