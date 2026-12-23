package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// anonymousSessionsPerMinute bounds POST /api/v1/auth/anonymous per device
// and per source address (R279): a session costs a user row at most once
// and a token set every time, so the limit only has to stop a loop.
const anonymousSessionsPerMinute = 10

// CheckAnonymousSessionLimit counts the request against the device's and the
// source address's window for the tenant. ErrRateLimited (or an error
// wrapping it) means one of the two is over the limit; ErrRateLimitUnavailable
// means the limiter could not be read and nothing was checked.
func (s *AuthService) CheckAnonymousSessionLimit(ctx context.Context, tenantID uuid.UUID, deviceID, ip string) error {
	if s.rateLimiter == nil {
		return nil
	}
	deviceKey := fmt.Sprintf("anon:device:%s:%s", tenantID, hashToken(deviceID))
	if err := s.rateLimiter.CheckAndIncrement(ctx, deviceKey, anonymousSessionsPerMinute); err != nil {
		return err
	}
	ipKey := fmt.Sprintf("anon:ip:%s:%s", tenantID, ip)
	if err := s.rateLimiter.CheckAndIncrement(ctx, ipKey, anonymousSessionsPerMinute); err != nil {
		return err
	}
	return nil
}
