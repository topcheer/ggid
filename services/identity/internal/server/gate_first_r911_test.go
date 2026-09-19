package server

// (#911 R42) Regression: the mutating /api/v1/admin/ backup + key-rotation
// endpoints and the /api/v1/plugins + cleanup-inactive surfaces lacked the
// in-service platform-admin gate while sibling handlers (handleBackupList,
// rls, secrets) already gated. Also pins the Verify-fallback dispatch: POST
// .../{id}/restore must reach the RESTORE handler, not answer "backup
// verification not implemented".

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestR911_AdminGateOnMutatingStubs(t *testing.T) {
	h := &HTTPHandler{}

	cases := []struct {
		name string
		path string
		body string
		call func(http.ResponseWriter, *http.Request)
	}{
		{"backup-trigger", "/api/v1/admin/backups/trigger", "", h.handleBackupTrigger},
		{"backup-verify", "/api/v1/admin/backups/b-1/verify", "", h.handleBackupVerify},
		{"backup-restore", "/api/v1/admin/backups/b-1/restore", "", h.handleBackupRestore},
		{"key-rotation", "/api/v1/admin/keys/rotate", `{"key_type":"jwt-signing"}`, h.handleKeyRotation},
		// (#910) wasm plugin lifecycle is code-execution grade.
		{"wasm-plugins", "/api/v1/plugins/upload", `{"name":"p"}`, h.handlePluginsRoute},
		// (#910) cleanup-inactive fabricates destructive user lifecycle.
		{"cleanup-inactive", "/api/v1/users/cleanup-inactive?days=90", "", h.handleCleanupInactive},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		w := httptest.NewRecorder()
		tc.call(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: without platform:admin scope expected 403, got %d", tc.name, w.Code)
		}

		req2 := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req2.Header.Set("X-Scopes", "platform:admin")
		w2 := httptest.NewRecorder()
		tc.call(w2, req2)
		// With the gate passed every one of these is an honest 501 stub.
		if w2.Code != http.StatusNotImplemented {
			t.Errorf("%s: with platform:admin scope expected 501 stub, got %d", tc.name, w2.Code)
		}
	}
}

func TestR911_BackupRestoreFallbackDispatch(t *testing.T) {
	h := &HTTPHandler{}
	// The mux registers handleBackupVerify as the /api/v1/admin/backups/
	// fallback; a restore path landing there must be dispatched to the
	// restore handler and answer with the RESTORE message, not
	// "backup verification not implemented".
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/b-1/restore", nil)
	req.Header.Set("X-Scopes", "platform:admin")
	w := httptest.NewRecorder()
	h.handleBackupVerify(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "restore not implemented") {
		t.Fatalf("expected restore-surface message, got %q", w.Body.String())
	}
}
