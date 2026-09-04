package service

// (#81 R37) Regression: the same TOTP code must never verify twice.
// Production wiring previously never persisted last_used_code (the wired
// repo's UpdateDevice did not write it and the schema had no column), so
// an intercepted code could be replayed sequentially, unlimited times.
// ConsumeTOTPCode's conditional UPDATE (IS DISTINCT FROM) is now the gate.

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

// setupEnabledDevice creates an enrolled+enabled device and returns the repo.
func setupEnabledDevice(t *testing.T, svc *MFAService, repo *mockMFARepo, userID uuid.UUID) {
	t.Helper()
	resp, err := svc.SetupMFA(mfaCtx(), userID, "replay-test")
	if err != nil {
		t.Fatalf("SetupMFA: %v", err)
	}
	code, _ := totp.GenerateCode(resp.Secret, time.Now())
	deviceID, _ := uuid.Parse(resp.DeviceID)
	if _, err := svc.VerifyMFA(mfaCtx(), deviceID, code); err != nil {
		t.Fatalf("VerifyMFA (enroll): %v", err)
	}
}

func TestMFAService_VerifyUserCode_SequentialReplayRejected(t *testing.T) {
	repo := newMockMFARepo()
	svc := NewMFAService(repo)
	userID := uuid.New()
	setupEnabledDevice(t, svc, repo, userID)

	// Fresh code in the +1 window (Skew=1 accepts it), distinct from the
	// enrollment code so the consume path (not the in-memory pre-check)
	// is what rejects the replay.
	resp, _ := svc.SetupMFA(mfaCtx(), userID, "x") // not used; keep lints calm
	_ = resp
	// Fetch the real secret via the mock repo.
	var secret string
	for _, d := range repo.devices {
		if d.UserID == userID {
			secret = d.Secret
		}
	}
	if secret == "" {
		t.Fatal("no device found")
	}
	code2, _ := totp.GenerateCode(secret, time.Now().Add(30*time.Second))

	if err := svc.VerifyUserCode(context.Background(), mfaTestTenantID, userID, code2); err != nil {
		t.Fatalf("first verification failed: %v", err)
	}
	if err := svc.VerifyUserCode(context.Background(), mfaTestTenantID, userID, code2); err == nil {
		t.Fatal("sequential replay of the same TOTP code was accepted - ConsumeTOTPCode gate broken (#81)")
	}
}

func TestMFAService_VerifyUserCode_ConcurrentReplayOnlyOneWins(t *testing.T) {
	repo := newMockMFARepo()
	svc := NewMFAService(repo)
	userID := uuid.New()
	setupEnabledDevice(t, svc, repo, userID)

	var secret string
	for _, d := range repo.devices {
		if d.UserID == userID {
			secret = d.Secret
		}
	}
	if secret == "" {
		t.Fatal("no device found")
	}
	code2, _ := totp.GenerateCode(secret, time.Now().Add(30*time.Second))

	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = svc.VerifyUserCode(context.Background(), mfaTestTenantID, userID, code2)
		}(i)
	}
	wg.Wait()

	successes := 0
	for _, err := range errs {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly 1 success out of %d concurrent verifications of one code, got %d (#81)", n, successes)
	}
}

func TestMockMFARepo_ConsumeTOTPCode_CompareAndSet(t *testing.T) {
	// Unit-level: the mock emulates the SQL IS DISTINCT FROM semantics the
	// real conditional UPDATE enforces.
	repo := newMockMFARepo()
	d := uuid.New()
	dev := &domain.MFADevice{ID: d, TenantID: mfaTestTenantID, UserID: uuid.New(), Secret: "JBSWY3DPEHPK3PXP", Enabled: true}
	repo.devices[d] = dev

	ok, err := repo.ConsumeTOTPCode(context.Background(), uuid.New(), d, "111111", 100)
	if err != nil || !ok {
		t.Fatalf("first consume: ok=%v err=%v", ok, err)
	}
	ok, err = repo.ConsumeTOTPCode(context.Background(), uuid.New(), d, "111111", 100)
	if err != nil || ok {
		t.Fatalf("second consume of same code: ok=%v err=%v - must be false (replay)", ok, err)
	}
	ok, err = repo.ConsumeTOTPCode(context.Background(), uuid.New(), d, "222222", 101)
	if err != nil || !ok {
		t.Fatalf("consume of new code: ok=%v err=%v", ok, err)
	}
	// (#297 R121) monotonic step CAS: the OLDER consumed code must not
	// replay after a newer code advanced the slot (the value-slot CAS
	// let it through because the slot now holds 222222 != 111111).
	ok, err = repo.ConsumeTOTPCode(context.Background(), uuid.New(), d, "111111", 100)
	if err != nil || ok {
		t.Fatalf("older-step replay after newer consume: ok=%v err=%v - must be false", ok, err)
	}
}
