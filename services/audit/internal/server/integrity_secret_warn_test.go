package httpserver

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// (#527 R304) The opt-in insecure default must not be silent: when
// GGID_AUDIT_INTEGRITY_ALLOW_INSECURE_DEFAULT arms the tamper-evidence HMAC
// with the hardcoded public constant, the first use has to log an
// operator-visible error naming the flag, the consequence, and the correct
// env var.
func TestWarnInsecureIntegrityDefaultLogsConsequenceAndFix(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	warnInsecureIntegrityDefault()

	out := buf.String()
	for _, want := range []string{
		"INSECURE",
		"GGID_AUDIT_INTEGRITY_ALLOW_INSECURE_DEFAULT",
		"GGID_AUDIT_INTEGRITY_KEY",
		"AUDIT_HASH_CHAIN_SECRET",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("insecure-default warning missing %q in output: %s", want, out)
		}
	}
}
