package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
)

// NotificationChannel defines a delivery channel.
type NotificationChannel string

const (
	ChEmail     NotificationChannel = "email"
	ChSMS       NotificationChannel = "sms"
	ChSlack     NotificationChannel = "slack"
	ChTeams     NotificationChannel = "teams"
	ChPagerDuty NotificationChannel = "pagerduty"
	ChWebhook   NotificationChannel = "webhook"
	ChInApp     NotificationChannel = "in_app"
)

// NotificationRule defines severity-based routing.
type NotificationRule struct {
	ID        string                `json:"id"`
	TenantID  string                `json:"tenant_id"`
	Severity  string                `json:"severity"` // critical, high, medium, low
	Channels  []NotificationChannel `json:"channels"`
	Enabled   bool                  `json:"enabled"`
	CreatedAt time.Time             `json:"created_at"`
}

// NotificationLogEntry records a sent notification.
type NotificationLogEntry struct {
	ID       string    `json:"id"`
	Rule     string    `json:"rule"`
	Severity string    `json:"severity"`
	Channel  string    `json:"channel"`
	Subject  string    `json:"subject"`
	Status   string    `json:"status"` // sent, failed, escalated
	SentAt   time.Time `json:"sent_at"`
	TenantID string    `json:"tenant_id"`
}

// notificationRepo manages notification rules + log in PG.
type notificationRepo struct {
	pool *pgxpool.Pool
}

func newNotificationRepo(pool *pgxpool.Pool) *notificationRepo {
	return &notificationRepo{pool: pool}
}

func (r *notificationRepo) EnsureSchema(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS notification_rules (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID, severity TEXT NOT NULL, channels TEXT[] NOT NULL,
			enabled BOOLEAN DEFAULT TRUE, created_at TIMESTAMPTZ DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS notification_log (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			rule TEXT, severity TEXT, channel TEXT,
			subject TEXT, status TEXT DEFAULT 'sent',
			sent_at TIMESTAMPTZ DEFAULT now()
		);
		-- (#275 R111) tenant binding: the log was platform-wide readable.
		ALTER TABLE notification_log ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT '';
		CREATE INDEX IF NOT EXISTS idx_notif_log_sent ON notification_log(sent_at DESC);
		CREATE INDEX IF NOT EXISTS idx_notif_rules_tenant ON notification_rules(tenant_id);
	`)
	return err
}

func (r *notificationRepo) CreateRule(ctx context.Context, rule *NotificationRule) error {
	if r.pool == nil {
		return nil
	}
	if rule.ID == "" {
		rule.ID = uuid.New().String()
	}
	channels := make([]string, len(rule.Channels))
	for i, c := range rule.Channels {
		channels[i] = string(c)
	}
	var tenantID any
	if rule.TenantID != "" {
		if tid, err := uuid.Parse(rule.TenantID); err == nil {
			tenantID = tid
		}
	}
	// (#431 R223) TEXT columns, zero prior caps: severity >32 chars or an
	// oversized channel list is a config bug or abuse, reject it.
	if len(rule.Severity) > 32 {
		return fmt.Errorf("severity exceeds 32 characters")
	}
	if len(channels) > 16 {
		return fmt.Errorf("too many channels (max 16)")
	}
	for _, ch := range channels {
		if len(ch) > 128 {
			return fmt.Errorf("channel name exceeds 128 characters")
		}
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO notification_rules (tenant_id,severity,channels,enabled) VALUES ($1,$2,$3,$4)`,
		tenantID, rule.Severity, channels, rule.Enabled)
	return err
}

func (r *notificationRepo) ListRules(ctx context.Context, tenantID string) ([]*NotificationRule, error) {
	if r.pool == nil {
		return []*NotificationRule{}, nil
	}
	rows, err := r.pool.Query(ctx,
		`SELECT id,severity,channels,enabled,created_at FROM notification_rules WHERE tenant_id::text = $1 OR tenant_id IS NULL ORDER BY created_at DESC`,
		tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*NotificationRule
	for rows.Next() {
		rule := &NotificationRule{}
		var channels []string
		if err := rows.Scan(&rule.ID, &rule.Severity, &channels, &rule.Enabled, &rule.CreatedAt); err != nil {
			continue
		}
		rule.Channels = make([]NotificationChannel, len(channels))
		for i, c := range channels {
			rule.Channels[i] = NotificationChannel(c)
		}
		result = append(result, rule)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

func (r *notificationRepo) LogNotification(ctx context.Context, entry *NotificationLogEntry) {
	if r.pool == nil || entry == nil {
		return
	}
	if entry.ID == "" {
		entry.ID = uuid.New().String()
	}
	trunc := func(s string, n int) string {
		if len(s) > n {
			return s[:n]
		}
		return s
	}
	r.pool.Exec(ctx,
		`INSERT INTO notification_log (rule,severity,channel,subject,status,tenant_id) VALUES ($1,$2,$3,$4,$5,$6)`,
		trunc(entry.Rule, 128), trunc(entry.Severity, 32), trunc(entry.Channel, 128), trunc(entry.Subject, 512), entry.Status, entry.TenantID)
}

// (#275 R111) tenant-scoped: was a platform-wide read (no WHERE at all).
// Rows written before the tenant_id column (default ”) are invisible to
// every tenant (fail-closed).
func (r *notificationRepo) ListLog(ctx context.Context, tenantID string, limit int) ([]*NotificationLogEntry, error) {
	if r.pool == nil {
		return []*NotificationLogEntry{}, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := r.pool.Query(ctx,
		`SELECT id,rule,severity,channel,subject,status,sent_at FROM notification_log WHERE tenant_id = $2 ORDER BY sent_at DESC LIMIT $1`, limit, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*NotificationLogEntry
	for rows.Next() {
		e := &NotificationLogEntry{}
		if err := rows.Scan(&e.ID, &e.Rule, &e.Severity, &e.Channel, &e.Subject, &e.Status, &e.SentAt); err != nil {
			continue
		}
		result = append(result, e)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return result, nil
}

// DefaultSeverityRouting returns channels for each severity level.
func DefaultSeverityRouting(severity string) []NotificationChannel {
	switch severity {
	case "critical":
		return []NotificationChannel{ChEmail, ChSMS, ChSlack, ChTeams, ChPagerDuty, ChWebhook, ChInApp}
	case "high":
		return []NotificationChannel{ChSlack, ChEmail}
	case "medium":
		return []NotificationChannel{ChEmail}
	case "low":
		return []NotificationChannel{ChInApp}
	default:
		return []NotificationChannel{ChInApp}
	}
}

// --- HTTP Handlers ---

func (h *HTTPHandler) handleNotificationRules(w http.ResponseWriter, r *http.Request) {
	// (#301 R123) the WRITE end of the notification routing rules: the
	// same file's log handler carries the #275 R111 gate with a comment
	// saying the in-service gate is the only protection - but R111 fixed
	// only the read end; any tenant user could forge tenant-wide alert
	// routing (severity->channel incl webhook/pagerduty endpoints).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var rule NotificationRule
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		validSev := map[string]bool{"critical": true, "high": true, "medium": true, "low": true}
		if !validSev[rule.Severity] {
			writeJSONError(w, http.StatusBadRequest, "severity must be critical, high, medium, or low")
			return
		}
		if len(rule.Channels) == 0 {
			rule.Channels = DefaultSeverityRouting(rule.Severity)
		}
		rule.Enabled = true
		rule.CreatedAt = time.Now().UTC()
		// (#275 R111) gateway-derived context, not the raw client header.
		// (#301 R123) hard requirement: the previous best-effort stamp let
		// a context-less write create an EMPTY-TenantID rule that the list
		// query treats as global via tenant_id IS NULL.
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr != nil || tc.TenantID == uuid.Nil {
			writeJSONError(w, http.StatusForbidden, "tenant context required")
			return
		}
		rule.TenantID = tc.TenantID.String()
		if h.notificationRepo != nil {
			if err := h.notificationRepo.CreateRule(r.Context(), &rule); err != nil {
				// (#433 R224) #426-family: a fabricated 201 on an alerting
				// rule means monitoring silently does not exist.
				slog.Error("notification rule create failed", "error", err)
				writeJSONError(w, http.StatusInternalServerError, "failed to create rule")
				return
			}
		}
		writeJSON(w, http.StatusCreated, rule)
	case http.MethodGet:
		// (#451 R239 sa-108) mirror the log branch below: ctx is REQUIRED
		// (not best-effort) and admin-gated - a missing ctx used to fall
		// back to "" which ListRules treats as tenant_id IS NULL = the
		// global cross-tenant rule set with its channel targets.
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr != nil {
			writeJSONError(w, http.StatusUnauthorized, "tenant context required")
			return
		}
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		tenantID := tc.TenantID.String()
		var rules []*NotificationRule
		if h.notificationRepo != nil {
			var err error
			rules, err = h.notificationRepo.ListRules(r.Context(), tenantID)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "notification store unavailable")
				return
			}
		}
		if rules == nil {
			rules = []*NotificationRule{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "count": len(rules)})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) handleNotificationLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "tenant context required")
		return
	}
	// (#275 R111) admin gate: the route sits outside every gateway admin
	// prefix, so the in-service gate is the only protection.
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	var log []*NotificationLogEntry
	if h.notificationRepo != nil {
		var err error
		log, err = h.notificationRepo.ListLog(r.Context(), tc.TenantID.String(), 50)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "notification store unavailable")
			return
		}
	}
	if log == nil {
		log = []*NotificationLogEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": log, "count": len(log)})
}

func (h *HTTPHandler) SetNotificationRepo(repo *notificationRepo) {
	h.notificationRepo = repo
}

var _ = fmt.Sprintf
