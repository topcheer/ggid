package server

// (#358 R169) regression: an import job whose processing goroutine dies
// (panic) must reach a terminal state, not strand at 'processing' forever.
// The abort marker is best-effort: nil-repo (not configured) and a
// panicking write (deferred context - a second panic there would crash the
// process) must both be survived silently.

import (
	"testing"
)

func TestMarkImportJobAborted_NilRepoNoPanic(t *testing.T) {
	h := &HTTPHandler{}
	// Must not panic; nil repo is the zero-value handler state.
	h.markImportJobAborted("job-nil", "internal panic (test)")
}

func TestMarkImportJobAborted_RecoveredWrite(t *testing.T) {
	// Non-nil but zero-value repo: Complete on a nil pool would panic -
	// the helper's own recover must swallow it (deferred-context rule).
	h := &HTTPHandler{importJobRepo: &importJobRepo{}}
	h.markImportJobAborted("job-zero", "internal panic (test)")
}
