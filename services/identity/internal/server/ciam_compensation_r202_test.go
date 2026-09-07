package server

import (
	"context"
	"testing"
	"time"
)

// (#393 R202) the compensation DELETE must survive the cancellation that
// (very often) caused the step failure: client abort / LB timeout fails the
// step with context.Canceled, and pre-fix the DELETE inherited the same
// dead ctx - tenant row stayed committed, slug permanently 409-poisoned.
func TestCompensationCtxSurvivesParentCancellation(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	cancelParent() // simulate the client abort that failed the step

	compCtx, cancel := compensationCtx(parent)
	defer cancel()

	if err := parent.Err(); err == nil {
		t.Fatal("test setup: parent must be canceled")
	}
	if err := compCtx.Err(); err != nil {
		t.Fatalf("compensation ctx must not inherit cancellation, got %v", err)
	}
	dl, ok := compCtx.Deadline()
	if !ok {
		t.Fatal("compensation ctx must carry its own bounded deadline")
	}
	if remain := time.Until(dl); remain <= 0 || remain > 10*time.Second {
		t.Fatalf("compensation deadline should be ~10s, got %v", remain)
	}
}
