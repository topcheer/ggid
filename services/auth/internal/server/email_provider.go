package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EmailConfig holds email provider settings.
type EmailConfig struct {
	Provider string `json:"provider"` // smtp, sendgrid, ses, mailgun
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	From     string `json:"from_email"`
	UseTLS   bool   `json:"use_tls"`
	APIKey   string `json:"-"` // never expose
	// (#313 R129) dial/deadline for SMTP - previously no timeout existed at
	// all (a blackholed host pinned handlers for minutes).
	Timeout time.Duration `json:"timeout"`
}

// smtpTimeout returns the configured timeout or a 10s default.
func (c *EmailConfig) smtpTimeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return 10 * time.Second
}

// EmailMessage represents an outbound email.
type EmailMessage struct {
	To       string            `json:"to"`
	Subject  string            `json:"subject"`
	Template string            `json:"template"`
	Data     map[string]string `json:"data"`
}

// emailRepo manages email config + log in PG.
type emailRepo struct {
	pool *pgxpool.Pool
	mu   sync.RWMutex // (#R200, sa-177/sa-178 P2) config is written by the
	// admin PUT while async send goroutines (registration, email-test)
	// read it field-by-field - an unsynchronized multi-field struct is a
	// torn read (new APIKey + old Host = PlainAuth ships credentials to a
	// decommissioned host) and -race-instant. Every sibling config handler
	// in this package already carries this lock; emailRepo was the outlier.
	config EmailConfig
}

// snapshot returns one consistent copy of the config, taken once per send
// so the 3-attempt retry loop also stays coherent (a PUT mid-retry used to
// silently retarget the remaining attempts at a different SMTP host).
func (r *emailRepo) snapshot() EmailConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.config
}

func newEmailRepo(pool *pgxpool.Pool) *emailRepo {
	return &emailRepo{
		pool:   pool,
		config: EmailConfig{Provider: "smtp", Host: "localhost", Port: 587, UseTLS: true, From: "noreply@ggid.local"},
	}
}

func (r *emailRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS email_log (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			to_addr TEXT NOT NULL, subject TEXT NOT NULL,
			template TEXT NOT NULL DEFAULT '', status TEXT DEFAULT 'pending',
			sent_at TIMESTAMPTZ, error TEXT DEFAULT '',
			created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_email_status ON email_log(status);
	`)
	return err
}

func (r *emailRepo) LogEmail(ctx context.Context, to, subject, template, status, errMsg string) {
	if r.pool == nil {
		return
	}
	r.pool.Exec(ctx, `INSERT INTO email_log (to_addr,subject,template,status,error,sent_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		to, subject, template, status, errMsg, time.Now().UTC())
}

// sanitizeEmailHeader (#567 R323) removes CR/LF per RFC 5322 - mirrors
// pkg/email sanitizeHeader, applied to every header built inline here.
func sanitizeEmailHeader(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "")
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return s
}

// SendEmail sends via SMTP (with retry). Returns error if all retries fail.
func (r *emailRepo) SendEmail(ctx context.Context, msg *EmailMessage) error {
	cfg := r.snapshot() // one consistent view for the whole send+retry
	body := r.renderTemplate(msg)
	// (#567 R323) RFC822 header sanitation (pkg/email sender.go
	// sanitizeHeader pattern): From/To/Subject all reach the wire as raw
	// headers - CRLF in any of them enables header injection (Bcc
	// smuggling) and Rcpt command-line pollution.
	fullMsg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=UTF-8\r\n\r\n%s",
		sanitizeEmailHeader(cfg.From), sanitizeEmailHeader(msg.To), sanitizeEmailHeader(msg.Subject), body)

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		err := r.sendSMTP(cfg, msg.To, fullMsg)
		if err == nil {
			r.LogEmail(ctx, msg.To, msg.Subject, msg.Template, "sent", "")
			return nil
		}
		lastErr = err
		if attempt < 2 {
			time.Sleep(time.Duration(attempt+1) * 2 * time.Second) // backoff between attempts only (no trailing sleep)
		}
	}
	r.LogEmail(ctx, msg.To, msg.Subject, msg.Template, "failed", lastErr.Error())
	return lastErr
}

func (r *emailRepo) sendSMTP(cfg EmailConfig, to, msg string) error {
	addr := net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port)) // IPv6-safe host:port (go vet)
	var auth smtp.Auth
	if cfg.Username != "" {
		auth = smtp.PlainAuth("", cfg.Username, cfg.APIKey, cfg.Host)
	}
	timeout := cfg.smtpTimeout()
	if cfg.UseTLS {
		return sendEmailTLSDeadline(addr, auth, cfg.From, []string{to}, []byte(msg), timeout)
	}
	// (#313 R129) smtp.SendMail has no deadline; dial with a bounded
	// net.Dialer ourselves and hand the client the same deadline.
	conn, derr := net.DialTimeout("tcp", addr, timeout)
	if derr != nil {
		return derr
	}
	defer conn.Close()
	if serr := conn.SetDeadline(time.Now().Add(timeout)); serr != nil {
		return serr
	}
	c, cerr := smtp.NewClient(conn, cfg.Host)
	if cerr != nil {
		return cerr
	}
	defer c.Close()
	return sendWithClient(c, cfg.Host, auth, cfg.From, []string{to}, []byte(msg))
}

// sendEmailTLSDeadline is sendEmailTLS with a bounded dial + deadline (#313).
func sendEmailTLSDeadline(addr string, auth smtp.Auth, from string, to []string, msg []byte, timeout time.Duration) error {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	if serr := conn.SetDeadline(time.Now().Add(timeout)); serr != nil {
		return serr
	}
	client, err := smtp.NewClient(conn, strings.Split(addr, ":")[0])
	if err != nil {
		return err
	}
	defer client.Close()
	if terr := client.StartTLS(&tls.Config{ServerName: strings.Split(addr, ":")[0]}); terr != nil {
		return terr
	}
	return sendWithClient(client, strings.Split(addr, ":")[0], auth, from, to, msg)
}

// sendWithClient performs STARTTLS-upgrade/AUTH/MAIL/RCPT/DATA over an
// established client.
func sendWithClient(c *smtp.Client, host string, auth smtp.Auth, from string, to []string, msg []byte) error {
	// (sa-239) smtp.SendMail opportunistically upgrades to STARTTLS when the
	// server advertises it; mirror that - otherwise PlainAuth refuses
	// unencrypted connections and credentials leak in cleartext.
	if ok, _ := c.Extension("STARTTLS"); ok {
		if terr := c.StartTLS(&tls.Config{ServerName: host}); terr != nil {
			return terr
		}
	}
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	return w.Close()
}

func sendEmailTLS(addr string, auth smtp.Auth, from string, to []string, msg []byte) error {
	client, err := smtp.Dial(addr)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.StartTLS(&tls.Config{ServerName: strings.Split(addr, ":")[0]}); err != nil {
		return err
	}
	if auth != nil {
		if err := client.Auth(auth); err != nil {
			return err
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := client.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	defer w.Close()
	_, err = w.Write(msg)
	return err
}

// renderTemplate renders email body from template name + data.
func (r *emailRepo) renderTemplate(msg *EmailMessage) string {
	switch msg.Template {
	case "email_verification":
		return fmt.Sprintf(`<html><body><h2>Verify Your Email</h2><p>Click <a href="%s/verify-email?token=%s">here</a> to verify your email.</p><p>This link expires in 24 hours.</p></body></html>`,
			msg.Data["base_url"], msg.Data["token"])
	case "password_reset":
		return fmt.Sprintf(`<html><body><h2>Reset Your Password</h2><p>Click <a href="%s/reset-password?token=%s">here</a> to reset your password.</p><p>This link expires in 30 minutes.</p></body></html>`,
			msg.Data["base_url"], msg.Data["token"])
	case "breach_notification":
		return fmt.Sprintf(`<html><body><h2>Security Alert</h2><p>%s</p><p>If this wasn't you, please contact your administrator immediately.</p></body></html>`,
			msg.Data["message"])
	case "test":
		return `<html><body><h2>Test Email</h2><p>This is a test email from GGID.</p></body></html>`
	default:
		return fmt.Sprintf(`<html><body><p>%s</p></body></html>`, msg.Data["body"])
	}
}

// --- HTTP Handlers ---

func (h *Handler) handleEmailConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := EmailConfig{Provider: "smtp", Host: "localhost", Port: 587, UseTLS: true, From: "noreply@ggid.local"}
		if h.emailRepo != nil {
			cfg = h.emailRepo.snapshot() // (#R200) torn-serialize guard
		}
		writeJSON(w, http.StatusOK, cfg)
	case http.MethodPut, http.MethodPost:
		var cfg EmailConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		validProviders := map[string]bool{"smtp": true, "sendgrid": true, "ses": true, "mailgun": true}
		if !validProviders[cfg.Provider] {
			writeError(w, http.StatusBadRequest, "provider must be smtp, sendgrid, ses, or mailgun")
			return
		}
		if h.emailRepo != nil {
			h.emailRepo.mu.Lock()
			h.emailRepo.config = cfg
			h.emailRepo.mu.Unlock()
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "provider": cfg.Provider})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *Handler) handleEmailTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		To string `json:"to"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.To == "" {
		writeError(w, http.StatusBadRequest, "to address required")
		return
	}
	// (#567 R323) the test endpoint used to feed req.To straight into the
	// SMTP headers with only a non-empty check - same validateEmail the
	// registration path applies.
	if !validateEmail(req.To) {
		writeError(w, http.StatusBadRequest, "invalid to address")
		return
	}
	if h.emailRepo != nil {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("goroutine panic", "location", "sendTestEmail", "error", r)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = h.emailRepo.SendEmail(ctx, &EmailMessage{
				To: req.To, Subject: "GGID Test Email", Template: "test",
				Data: map[string]string{},
			})
		}()
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "queued", "to": req.To, "message": "test email queued for delivery"})
}

func (h *Handler) SetEmailRepo(repo *emailRepo) {
	h.emailRepo = repo
}

var _ = uuid.New
