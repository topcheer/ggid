package service

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"time"

	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

// MFAService handles TOTP device registration and verification.
type MFAService struct {
	repo           repository.MFADeviceRepository
	backupCodeRepo BackupCodeRepository
}

// NewMFAService creates a new MFAService.
func NewMFAService(repo repository.MFADeviceRepository) *MFAService {
	return &MFAService{repo: repo}
}

// NewMFAServiceWithBackupCodes creates MFAService with backup code repo for cascade cleanup.
func NewMFAServiceWithBackupCodes(repo repository.MFADeviceRepository, bcr BackupCodeRepository) *MFAService {
	return &MFAService{repo: repo, backupCodeRepo: bcr}
}

// SetupResponse is returned by SetupMFA.
type SetupResponse struct {
	DeviceID  string `json:"device_id"`
	Secret    string `json:"secret"`
	QRCodeURI string `json:"qr_code_uri"` // otpauth:// URI for QR code generation
}

// SetupMFA generates a new TOTP secret for the user and returns it for QR code display.
// The device is created in disabled state — it must be verified before activation.
func (s *MFAService) SetupMFA(ctx context.Context, userID uuid.UUID, deviceName string) (*SetupResponse, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("tenant context required")
	}

	// Check if user already has an enabled device.
	existing, _ := s.repo.GetEnabledDevice(ctx, tc.TenantID, userID)
	if existing != nil {
		return nil, fmt.Errorf("MFA already enabled — disable first to reconfigure")
	}

	// Clean up any previous unverified devices to prevent duplicates
	// when users retry setup multiple times.
	allDevices, _ := s.repo.ListDevicesByUser(ctx, tc.TenantID, userID)
	for _, dev := range allDevices {
		if dev.VerifiedAt == nil {
			_ = s.repo.DeleteDevice(ctx, tc.TenantID, dev.ID)
		}
	}

	// Generate TOTP key.
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "GGID",
		AccountName: userID.String(),
		Period:      30,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return nil, fmt.Errorf("generate totp key: %w", err)
	}

	if deviceName == "" {
		deviceName = "default"
	}

	device := &domain.MFADevice{
		ID:        uuid.New(),
		TenantID:  tc.TenantID,
		UserID:    userID,
		Name:      deviceName,
		Secret:    key.Secret(),
		Algorithm: "SHA1",
		Digits:    6,
		Period:    30,
		Enabled:   false, // not enabled until verified
	}

	if err := s.repo.CreateDevice(ctx, device); err != nil {
		return nil, fmt.Errorf("create mfa device: %w", err)
	}

	return &SetupResponse{
		DeviceID:  device.ID.String(),
		Secret:    key.Secret(),
		QRCodeURI: key.URL(),
	}, nil
}

// VerifyMFA verifies a TOTP code. On first verification, the device is enabled.
// On subsequent verifications, it returns success if the code is valid.
// Returns wasFirstEnrollment=true when the device transitioned from disabled to enabled.
func (s *MFAService) VerifyMFA(ctx context.Context, deviceID uuid.UUID, code string) (bool, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return false, fmt.Errorf("tenant context required")
	}

	device, err := s.repo.GetDeviceByID(ctx, tc.TenantID, deviceID)
	if err != nil {
		return false, fmt.Errorf("device not found: %w", err)
	}

	// Validate TOTP code.
	// Use ValidateCustom with Skew=1 to tolerate ±1 time step (30s) of clock
	// drift between the user's authenticator app and the server — the default
	// totp.Validate() uses Skew=0 and rejects any clock skew, causing
	// legitimate users with slightly drifted clocks to fail MFA.
	valid, err := totp.ValidateCustom(code, device.Secret, time.Now().UTC(),
		totp.ValidateOpts{
			Period:    30,
			Skew:      1, // accept previous and next 30-second windows
			Digits:    otp.DigitsSix,
			Algorithm: otp.AlgorithmSHA1,
		})
	if err != nil || !valid {
		return false, ErrInvalidMFACode
	}

	// Replay protection (RFC 6238 §5.2): reject reuse of the same TOTP code.
	// Constant-time compare prevents timing attacks.
	if len(device.LastUsedCode) > 0 && subtle.ConstantTimeCompare([]byte(device.LastUsedCode), []byte(code)) == 1 {
		return false, ErrInvalidMFACode
	}

	// (#297 R121) consume the enrollment code ATOMICALLY like the login
	// path - the previous in-memory LastUsedCode write went through
	// UpdateDevice which never persists the column, so the enrollment
	// code stayed unconsumed and replayed as the login second factor.
	step, ok := totpMatchedStep(device.Secret, code)
	if !ok {
		return false, ErrInvalidMFACode
	}
	consumed, err := s.repo.ConsumeTOTPCode(ctx, tc.TenantID, device.ID, code, step)
	if err != nil {
		return false, fmt.Errorf("record used mfa code: %w", err)
	}
	if !consumed {
		return false, ErrInvalidMFACode
	}

	// If not yet verified, enable the device.
	wasFirstEnrollment := false
	if !device.Enabled {
		now := time.Now()
		device.Enabled = true
		device.VerifiedAt = &now
		wasFirstEnrollment = true
	}
	device.LastUsedCode = code
	if err := s.repo.UpdateDevice(ctx, device); err != nil {
		return false, fmt.Errorf("update device: %w", err)
	}

	return wasFirstEnrollment, nil
}

// VerifyUserCode finds the user's enabled device and validates the code.
// Used during login MFA challenge.
// totpMatchedStep (#297 R121) returns the time-step number whose code
// matched, mirroring ValidateCustom's Skew=1 acceptance window. The step
// feeds the monotonic last_used_step CAS so an OLDER consumed code cannot
// replay after a newer code advances the slot.
func totpMatchedStep(secret, code string) (int64, bool) {
	now := time.Now().UTC()
	opts := totp.ValidateOpts{Period: 30, Skew: 1, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1}
	cur := now.Unix() / 30
	for _, off := range []int64{-1, 0, 1} {
		c, err := totp.GenerateCodeCustom(secret, now.Add(time.Duration(off*30)*time.Second), opts)
		// (#605 R35) the old `c == code && CTC(...)` short-circuited: Go string
		// equality early-exits on first mismatch, so the constant-time
		// compare was dead code. CTC alone is both the comparison and
		// the timing guard.
		if err == nil && subtle.ConstantTimeCompare([]byte(c), []byte(code)) == 1 {
			return cur + off, true
		}
	}
	return 0, false
}

func (s *MFAService) VerifyUserCode(ctx context.Context, tenantID, userID uuid.UUID, code string) error {
	device, err := s.repo.GetEnabledDevice(ctx, tenantID, userID)
	if err != nil {
		return fmt.Errorf("no enabled MFA device: %w", err)
	}
	if device == nil {
		return fmt.Errorf("no enabled MFA device")
	}

	// SECURITY (RFC 6238 §5.2): reject replay of previously used codes.
	// Constant-time compare prevents timing attacks.
	if len(device.LastUsedCode) > 0 && subtle.ConstantTimeCompare([]byte(device.LastUsedCode), []byte(code)) == 1 {
		return ErrInvalidMFACode
	}

	// Use ValidateCustom with Skew=1 to match VerifyMFA behavior — tolerates
	// ±1 time step (30s) of clock drift between user's authenticator and server.
	// Using totp.Validate() (Skew=0) here would reject legitimate codes that
	// VerifyMFA accepts, causing login MFA failures for users with slight clock skew.
	valid, err := totp.ValidateCustom(code, device.Secret, time.Now().UTC(),
		totp.ValidateOpts{
			Period:    30,
			Skew:      1,
			Digits:    otp.DigitsSix,
			Algorithm: otp.AlgorithmSHA1,
		})
	if err != nil || !valid {
		return ErrInvalidMFACode
	}

	// Persist the used code atomically (#81 R37, hardened #297 R121): the
	// monotonic step CAS (last_used_step < $step) makes the SECOND
	// verification of the same code fail even under concurrency AND stops
	// an older consumed code replaying after a newer code advances the
	// slot within the Skew window (the previous IS DISTINCT FROM value
	// slot only rejected the immediately-preceding code string).
	step, ok := totpMatchedStep(device.Secret, code)
	if !ok {
		return ErrInvalidMFACode
	}
	consumed, err := s.repo.ConsumeTOTPCode(ctx, tenantID, device.ID, code, step)
	if err != nil {
		return fmt.Errorf("record used mfa code: %w", err)
	}
	if !consumed {
		return ErrInvalidMFACode
	}

	return nil
}

// DisableMFA removes the user's MFA device.
func (s *MFAService) DisableMFA(ctx context.Context, deviceID uuid.UUID) error {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return fmt.Errorf("tenant context required")
	}

	// Get device before deletion to know user/tenant for cascade check.
	device, _ := s.repo.GetDeviceByID(ctx, tc.TenantID, deviceID)

	if err := s.repo.DeleteDevice(ctx, tc.TenantID, deviceID); err != nil {
		return err
	}

	// SECURITY: If this was the last MFA device, clean up backup codes
	// to prevent orphaned codes from being used after MFA is disabled.
	if device != nil && !s.HasMFAEnabled(ctx, tc.TenantID, device.UserID) {
		if s.backupCodeRepo != nil {
			_ = s.backupCodeRepo.DeleteAll(ctx, tc.TenantID, device.UserID)
		}
	}
	return nil
}

// HasMFAEnabled returns true if the user has any enabled MFA device.
//
// (#292 R119) fail-closed on read errors: the previous `device, _ :=`
// swallow returned false whenever GetEnabledDevice failed (pool
// exhaustion, transient disconnect - exactly the degraded-DB moments
// when MFA matters most), and the login path then skipped the MFA
// challenge entirely and minted a token for a password-only login.
// An unreadable device store now reports ENABLED: the user gets the
// challenge, and the code verification re-reads the store - a genuine
// outage blocks login (safe) instead of silently dropping the second
// factor.
func (s *MFAService) HasMFAEnabled(ctx context.Context, tenantID, userID uuid.UUID) bool {
	device, err := s.repo.GetEnabledDevice(ctx, tenantID, userID)
	if err != nil {
		slog.Error("MFA: enabled-device lookup failed - treating as MFA-enrolled (fail closed)",
			"tenant_id", tenantID, "user_id", userID, "error", err)
		return true
	}
	return device != nil
}

// ListDevices returns all MFA devices for a user.
func (s *MFAService) ListDevices(ctx context.Context, userID uuid.UUID) ([]*domain.MFADevice, error) {
	tc, err := tenant.FromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("tenant context required")
	}
	return s.repo.ListDevicesByUser(ctx, tc.TenantID, userID)
}

// ErrInvalidMFACode is returned when a TOTP code is invalid.
var ErrInvalidMFACode = fmt.Errorf("invalid MFA code")
