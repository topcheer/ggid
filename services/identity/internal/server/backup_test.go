package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBackupRepo_NilPool(t *testing.T) {
	repo := newBackupRepo(nil)
	backups, err := repo.List(nil, 10)
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if len(backups) != 0 {
		t.Error("nil pool should return empty")
	}
}

// (#246 R98) TriggerBackup must fail honestly - it previously fabricated
// Status:"completed" with a fake s3:// location on every call.
func TestBackupRepo_TriggerNotImplemented(t *testing.T) {
	repo := newBackupRepo(nil)
	backup, err := repo.TriggerBackup(nil, "test-tenant", "full")
	if err == nil {
		t.Fatal("TriggerBackup must return an error until a real backup engine exists")
	}
	if backup != nil {
		t.Fatal("TriggerBackup must not synthesize a record")
	}
}

// (#246 R98) the trigger/verify/restore handlers must return 501, never a
// fabricated completed/verified/initiated status. (#911 R42) they are now
// gated on platform:admin like handleBackupList - the 501 assertions run
// with the scope header set.
func TestBackupHandlers_NotImplemented501(t *testing.T) {
	h := &HTTPHandler{}
	mk := func(path string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("X-Scopes", "platform:admin")
		return req
	}
	w := httptest.NewRecorder()
	h.handleBackupTrigger(w, mk("/api/v1/admin/backups/trigger"))
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("trigger must 501, got %d", w.Code)
	}
	w2 := httptest.NewRecorder()
	h.handleBackupVerify(w2, mk("/api/v1/admin/backups/x/verify"))
	if w2.Code != http.StatusNotImplemented {
		t.Fatalf("verify must 501, got %d", w2.Code)
	}
	w3 := httptest.NewRecorder()
	h.handleBackupRestore(w3, mk("/api/v1/admin/backups/x/restore"))
	if w3.Code != http.StatusNotImplemented {
		t.Fatalf("restore must 501, got %d", w3.Code)
	}
}

func TestBackupRecord_Struct(t *testing.T) {
	b := &BackupRecord{Type: "wal", Status: "completed", SizeBytes: 1024}
	if b.Type != "wal" {
		t.Error("type mismatch")
	}
	if b.SizeBytes != 1024 {
		t.Error("size mismatch")
	}
}

func TestBackupRepo_VerifyNilPool(t *testing.T) {
	repo := newBackupRepo(nil)
	if err := repo.MarkVerified(nil, "test-tenant", "test-id"); err != nil {
		t.Errorf("nil pool should not error: %v", err)
	}
}

func TestBackupRepo_CompleteNilPool(t *testing.T) {
	repo := newBackupRepo(nil)
	if err := repo.MarkCompleted(nil, "test-tenant", "test-id", 2048, "s3://test"); err != nil {
		t.Errorf("nil pool should not error: %v", err)
	}
}
