package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Email verification: issuing the link, delivering it, and recording the
// address as verified once the link is opened.
//
// The token lives in Redis for 24 hours. Opening the link consumes it and
// tells the identity service, which is where login reads the verified flag
// from; until then, with AUTH_REQUIRE_EMAIL_VERIFICATION on, the password
// login of that account is refused.

var (
	// ErrVerificationTokenInvalid is returned for a verification token that
	// does not exist, has expired or was already used.
	ErrVerificationTokenInvalid = errors.New("invalid or expired verification token")

	// ErrEmailVerificationRequired is returned by VerifyCredentials when the
	// account's email has not been verified and the deployment requires it.
	ErrEmailVerificationRequired = errors.New("email verification required")

	// ErrEmailDeliveryUnavailable is returned when a link should be mailed
	// and no mailer is configured.
	ErrEmailDeliveryUnavailable = errors.New("email delivery is not configured")
)

// verificationRetryTTL is how long a consumed token is put back for when the
// step after consumption fails: enough for the person to open the link
// again, short enough not to matter.
const verificationRetryTTL = 10 * time.Minute

// per-address and per-client limits on verification mail, per minute. One
// link a minute is plenty for a person and too little for a mail-bomb run.
const (
	verificationMailPerAddress = 3
	verificationMailPerClient  = 10
)

// DevModeEnabled reports whether the process runs with the development
// conveniences on: a token that cannot be mailed is logged instead.
func DevModeEnabled() bool {
	switch os.Getenv("GGID_ENV") {
	case "test", "dev":
		return true
	}
	return os.Getenv("DEV_MODE") == "true" || os.Getenv("GGID_DEV_MODE") == "true"
}

// RequireEmailVerification reports whether password login requires a
// verified email.
func (s *AuthService) RequireEmailVerification() bool {
	return s.cfg != nil && s.cfg.RequireEmailVerification
}

// EmailDeliveryAvailable reports whether a verification link can reach a
// mailbox: a mailer is wired, or the process runs in development mode where
// the link is read from the log.
func (s *AuthService) EmailDeliveryAvailable() bool {
	return s.emailSender != nil || DevModeEnabled()
}

// SendVerificationEmail issues a verification token (24h TTL), mails the
// link without waiting for the mail to go out, and returns the token. The
// token matters only where nothing can be mailed (development): no caller
// hands it to a client outside development mode.
func (s *AuthService) SendVerificationEmail(ctx context.Context, tenantID, userID uuid.UUID, email string) (string, error) {
	if s.emailService == nil {
		return "", fmt.Errorf("email service not configured")
	}
	token, err := s.emailService.IssueVerificationToken(ctx, tenantID, userID, email)
	if err != nil {
		return "", err
	}
	s.deliverVerificationEmail(email, token)
	return token, nil
}

// CheckEmailVerificationLimit bounds how much verification mail one address
// can be sent and how much one client can request, per minute.
func (s *AuthService) CheckEmailVerificationLimit(ctx context.Context, tenantID uuid.UUID, email, client string) error {
	if s.rateLimiter == nil {
		return nil
	}
	addressKey := fmt.Sprintf("emailverify:addr:%s:%s", tenantID, hashToken(strings.ToLower(strings.TrimSpace(email))))
	if err := s.rateLimiter.CheckAndIncrement(ctx, addressKey, verificationMailPerAddress); err != nil {
		return ErrRateLimited
	}
	clientKey := fmt.Sprintf("emailverify:client:%s", client)
	if err := s.rateLimiter.CheckAndIncrement(ctx, clientKey, verificationMailPerClient); err != nil {
		return ErrRateLimited
	}
	return nil
}

// CompleteEmailVerification consumes a verification token and records the
// email as verified with the identity service, which is what login reads.
func (s *AuthService) CompleteEmailVerification(ctx context.Context, token string) (tenantID, userID uuid.UUID, err error) {
	if s.emailService == nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("email service not configured")
	}
	tenantID, userID, email, err := s.emailService.VerifyEmailToken(ctx, token)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("%w: %w", ErrVerificationTokenInvalid, err)
	}
	if s.identityClient == nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("identity client not configured")
	}
	if err := s.identityClient.MarkEmailVerified(ctx, tenantID, userID, email); err != nil {
		// The token is consumed by now. Put it back for a while, so the
		// same link works once the identity service answers again instead
		// of sending the person through a new round of mail.
		if rerr := s.emailService.RestoreVerificationToken(ctx, token, tenantID, userID, email); rerr != nil {
			slog.Error("email verification: could not restore the token after a failed mark", "error", rerr)
		}
		return uuid.Nil, uuid.Nil, fmt.Errorf("mark email verified: %w", err)
	}
	slog.Info("email verification: address verified", "tenant_id", tenantID, "user_id", userID)
	return tenantID, userID, nil
}

// deliverVerificationEmail hands the link to the mailer in the background.
// The request context dies with the response, so the goroutine carries its
// own; waiting for an SMTP exchange inline would also make the register and
// resend answers as slow as the mail server.
func (s *AuthService) deliverVerificationEmail(email, token string) {
	if s.emailSender == nil {
		return
	}
	subject := "Verify your email address"
	body := fmt.Sprintf("Confirm this email address by opening the link below. The link expires in 24 hours.\n\n%s\n\nIf you did not sign up, you can ignore this email.", verificationLink(token))
	addr := email
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("verification email goroutine panic", "recover", rec)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := s.emailSender.Send(ctx, addr, subject, body); err != nil {
			slog.Error("email verification: send failed", "email", maskEmail(addr), "error", err)
			return
		}
		slog.Info("email verification: link sent", "email", maskEmail(addr))
	}()
}

// verificationLink is where the mailed link points: this service's public
// verify endpoint, reached through the console origin like every other API
// call (the console proxies /api to the gateway). It answers a browser with
// a page and anything else with JSON.
func verificationLink(token string) string {
	return consoleBaseURL() + "/api/v1/auth/verify-email?token=" + url.QueryEscape(token)
}

// consoleBaseURL is the public origin of the console, the base the mails
// link to.
func consoleBaseURL() string {
	base := os.Getenv("CONSOLE_BASE_URL")
	if base == "" {
		base = "https://ggid-console.iot2.win"
	}
	return strings.TrimRight(base, "/")
}

// RestoreVerificationToken puts back a token that VerifyEmailToken has just
// consumed, for the case where the step after consumption failed.
func (s *EmailService) RestoreVerificationToken(ctx context.Context, token string, tenantID, userID uuid.UUID, email string) error {
	if s == nil || s.rdb == nil {
		return fmt.Errorf("email service not configured")
	}
	key := fmt.Sprintf("ggid:emailverify:%s", hashToken(token))
	val := fmt.Sprintf("%s:%s:%s", tenantID, userID, email)
	return s.rdb.Set(ctx, key, val, verificationRetryTTL).Err()
}

// MarkEmailVerified records the email as verified for the cached user.
func (n *NoopIdentityClient) MarkEmailVerified(_ context.Context, _ uuid.UUID, userID uuid.UUID, _ string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.init()
	if u, ok := n.users[userID]; ok {
		u.EmailVerified = true
	}
	return nil
}
