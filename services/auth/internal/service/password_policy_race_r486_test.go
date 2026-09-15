package service

// (R486 sa-63 NEW-1) pin: runtime password-policy updates vs the login
// hot path. Admin PUTs write the whole policy struct (including the
// Blacklist slice header) while Validate/lockout helpers read it on every
// login/register - unsynchronized that is a data race with a torn-slice
// read window. Run with -race (verify-ci does) to catch regressions.

import (
	"sync"
	"testing"
	"time"

	"github.com/ggid/ggid/services/auth/internal/conf"
)

func TestPasswordPolicyConcurrentAccess_R486(t *testing.T) {
	cfg := &conf.Config{Password: conf.PasswordPolicy{
		MinLength:   8,
		MaxLength:   72,
		MaxAttempts: 5,
		Blacklist:   []string{"password", "12345678", "qwertyui"},
	}}
	ps := NewPasswordService(cfg.Password, nil, nil)
	svc := NewAuthService(cfg, nil, nil, nil, nil, ps, NewRateLimiter(nil), nil, nil)

	policyA := cfg.Password
	policyA.MinLength = 10
	policyB := cfg.Password
	policyB.MinLength = 12
	policyB.Blacklist = []string{"letmein123"}

	stop := make(chan struct{})
	var wg sync.WaitGroup

	// Writers: two admin faces racing (SetPasswordPolicy whole-policy and
	// UpdatePasswordPolicy read-modify-write).
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if i%2 == 0 {
					svc.SetPasswordPolicy(policyA)
				} else {
					_ = svc.UpdatePasswordPolicy(nil, nil, nil, nil, nil, []string{"hunter2xx"})
				}
			}
		}(i)
	}
	// Readers: login hot path (Validate ranges the Blacklist) + lockout
	// helpers + handler getter.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = ps.Validate("Sup3rSecret!")
				_ = svc.PasswordPolicy()
				_ = svc.MaxLoginAttempts()
				_ = svc.LockoutDurationSeconds()
			}
		}()
	}

	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()

	// Behavior after the storm: the last write must be visible and both
	// copies (passwordService source + cfg mirror) must agree.
	got := svc.PasswordPolicy()
	if got.MinLength < 8 || got.MinLength > 128 {
		t.Fatalf("post-storm policy corrupted: %+v", got)
	}
	if svc.cfg != nil && svc.cfg.Password.MinLength != got.MinLength {
		t.Fatalf("cfg mirror diverged from passwordService source: cfg.min=%d ps.min=%d", svc.cfg.Password.MinLength, got.MinLength)
	}
}
