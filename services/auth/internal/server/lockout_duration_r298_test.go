package server

import (
	"testing"
	"time"
)

// (#513 R298) password-policy LockDuration must mirror the
// login-velocity twin (#168 R67) bounds 0 < d <= 168h: a negative duration
// flowed end-to-end into locked_until = NOW() + negative (past timestamp
// -> lockout never applies, fail-open) and 100000h was a de-facto permanent
// lock. Twin reference: login_velocity_handler.go:33.
func TestValidLockDuration_R298(t *testing.T) {
	if validLockDuration(-5 * time.Minute) {
		t.Fatal("negative lock duration must be rejected (fail-open path) (#513 R298)")
	}
	if validLockDuration(0) {
		t.Fatal("zero lock duration must be rejected (#513 R298)")
	}
	if validLockDuration(100000 * time.Hour) {
		t.Fatal("100000h lock duration must be rejected (de-facto permanent lock) (#513 R298)")
	}
	if !validLockDuration(15*time.Minute) || !validLockDuration(time.Hour) || !validLockDuration(168*time.Hour) {
		t.Fatal("normal and boundary (168h) lock durations must be accepted (#513 R298)")
	}
	if validLockDuration(168*time.Hour + time.Minute) {
		t.Fatal("just over 168h must be rejected (#513 R298)")
	}
}
