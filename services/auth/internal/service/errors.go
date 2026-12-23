package service

import (
	"errors"

	"github.com/ggid/ggid/services/auth/internal/domain"
)

// Service-level errors returned to callers.
var (
	ErrInvalidCredentials      = errors.New("invalid username or password")
	ErrAccountLocked           = errors.New("account is temporarily locked due to too many failed attempts")
	ErrRateLimited             = errors.New("rate limit exceeded")
	ErrRateLimitUnavailable    = errors.New("rate limit store unavailable")
	ErrSessionNotFound         = domain.ErrSessionNotFound // aliases the domain sentinel (repository returns it too)
	ErrSessionExpired          = errors.New("session has expired")
	ErrCredentialAlreadyExists = errors.New("credential already exists")
	ErrPhoneOTPFailed          = errors.New("phone OTP verification failed")
	ErrMFASetupRequired        = errors.New("MFA setup required: tenant enforces MFA but user has not enrolled")
)
