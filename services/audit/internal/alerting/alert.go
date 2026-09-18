// Package alerting provides real-time alerting for audit events.
//
// An AlertEngine evaluates incoming audit events against AlertRules.
// When a rule's condition is met (e.g., threshold exceeded), the engine
// fires notifications to configured channels (webhook, email).
package alerting

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"
)

// AlertCondition defines the event field and comparison operator.
type AlertCondition struct {
	Field    string `json:"field"`    // e.g., "action", "user_id", "ip_address"
	Operator string `json:"operator"` // "eq", "neq", "contains", "gt", "lt"
	Value    any    `json:"value"`    // comparison value
}

// AlertAction defines what happens when a rule fires.
type AlertAction struct {
	Type   string            `json:"type"`   // "webhook", "email"
	Target string            `json:"target"` // URL or email address
	Params map[string]string `json:"params"` // extra headers, subject, etc.
}

// AlertRule defines a single alerting rule.
type AlertRule struct {
	ID        string         `json:"id"`
	TenantID  string         `json:"tenant_id"`
	Name      string         `json:"name"`
	Condition AlertCondition `json:"condition"`
	Threshold int            `json:"threshold"` // fire after N matches
	Window    time.Duration  `json:"window"`    // within this time window
	Actions   []AlertAction  `json:"actions"`
	Enabled   bool           `json:"enabled"`
}

// AlertEvent represents an audit event to evaluate.
type AlertEvent struct {
	TenantID  string         `json:"tenant_id"`
	Action    string         `json:"action"`
	UserID    string         `json:"user_id"`
	IPAddress string         `json:"ip_address"`
	Timestamp time.Time      `json:"timestamp"`
	Fields    map[string]any `json:"fields"`
}

// Alert represents a fired alert.
type Alert struct {
	RuleID   string    `json:"rule_id"`
	RuleName string    `json:"rule_name"`
	TenantID string    `json:"tenant_id"`
	Trigger  string    `json:"trigger"` // what matched
	Count    int       `json:"count"`
	FiredAt  time.Time `json:"fired_at"`
}

// Notifier sends alert notifications.
type Notifier interface {
	Notify(ctx context.Context, alert *Alert, actions []AlertAction) error
}

// WebhookNotifier sends alerts via HTTP POST with HMAC-SHA256 signature.
// The signature header X-GGID-Signature allows receivers to verify authenticity.
type WebhookNotifier struct {
	URL    string
	Secret string // HMAC signing secret (from ALERT_WEBHOOK_SECRET env)
	client *http.Client
}

// NewWebhookNotifier builds a notifier with its HTTP client initialized
// eagerly. (#199 R78 follow-up, R79): Notify now runs outside the engine
// lock and is reached concurrently from the NATS and ITDR callbacks, so
// the old lazy nil-check-and-assign on w.client was a genuine data race.
func NewWebhookNotifier(url, secret string) *WebhookNotifier {
	return &WebhookNotifier{
		URL:    url,
		Secret: secret,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

func (w *WebhookNotifier) Notify(ctx context.Context, alert *Alert, actions []AlertAction) error {
	if w.URL == "" {
		return nil
	}
	if w.client == nil {
		// Zero-value fallback for notifiers built as struct literals in
		// tests; production uses NewWebhookNotifier.
		w.client = &http.Client{Timeout: 10 * time.Second}
	}

	payload := map[string]any{
		"rule_id":   alert.RuleID,
		"rule_name": alert.RuleName,
		"tenant_id": alert.TenantID,
		"trigger":   alert.Trigger,
		"count":     alert.Count,
		"fired_at":  alert.FiredAt.Format(time.RFC3339),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal alert: %w", err)
	}

	// SSRF protection: validate webhook URL before sending.
	if err := validateAlertWebhookURL(w.URL); err != nil {
		return fmt.Errorf("alert webhook URL validation: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", w.URL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	// HMAC-SHA256 signature for webhook verification.
	if w.Secret != "" {
		mac := hmac.New(sha256.New, []byte(w.Secret))
		mac.Write(body)
		sig := hex.EncodeToString(mac.Sum(nil))
		req.Header.Set("X-GGID-Signature", "sha256="+sig)
	}

	resp, err := w.client.Do(req)
	if err != nil {
		slog.Error("webhook alert failed", "url", w.URL, "error", err)
		return err
	}
	resp.Body.Close()

	if resp.StatusCode >= 400 {
		slog.Warn("webhook returned error status", "url", w.URL, "status", resp.StatusCode)
	} else {
		slog.Info("webhook alert sent", "rule", alert.RuleName, "url", w.URL, "status", resp.StatusCode)
	}
	return nil
}

// AlertEngine evaluates events against rules.
type AlertEngine struct {
	mu       sync.RWMutex
	rules    map[string]*AlertRule
	counts   map[string][]time.Time // rule_id → match timestamps
	notifier Notifier
}

// NewAlertEngine creates a new engine.
func NewAlertEngine(notifier Notifier) *AlertEngine {
	return &AlertEngine{
		rules:    make(map[string]*AlertRule),
		counts:   make(map[string][]time.Time),
		notifier: notifier,
	}
}

// AddRule registers an alert rule.
func (e *AlertEngine) AddRule(rule *AlertRule) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rules[rule.ID] = rule
}

// ValidateAlertRule checks an alert rule before it enters the engine.
// (#885 R75) both load paths (the ALERT_RULES_CONFIG file and the
// alert_rules table) fed rules into AddRule verbatim: threshold<=0 made
// every matching event fire (alert storm - len(counts)>=0 is always
// true), and window<=0 either cleared the window every tick or silenced
// the rule forever. Mirrors the validateAlertEvalConfig precedent in
// this package. AddRule itself keeps plain CRUD semantics.
func ValidateAlertRule(rule *AlertRule) error {
	if rule == nil {
		return fmt.Errorf("nil alert rule")
	}
	if rule.ID == "" {
		return fmt.Errorf("alert rule: empty id")
	}
	if rule.Threshold < 1 {
		return fmt.Errorf("alert rule %s: threshold must be >= 1, got %d", rule.ID, rule.Threshold)
	}
	if rule.Window <= 0 {
		return fmt.Errorf("alert rule %s: window must be > 0, got %s", rule.ID, rule.Window)
	}
	return nil
}

// RemoveRule removes a rule by ID.
func (e *AlertEngine) RemoveRule(ruleID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.rules, ruleID)
	delete(e.counts, ruleID)
}

// ListRules returns all rules for a tenant.
func (e *AlertEngine) ListRules(tenantID string) []*AlertRule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var result []*AlertRule
	for _, r := range e.rules {
		if r.TenantID == tenantID {
			result = append(result, r)
		}
	}
	return result
}

// Evaluate checks an event against all rules. Returns any alerts fired.
// SECURITY/PERF (#199 R78): notifications fire AFTER the engine lock is
// released. The old code called notifier.Notify synchronously inside the
// locked section - one unreachable webhook (10s HTTP timeout + blocking
// DNS with no deadline) stalled the serial NATS ingest callback for every
// audit event AND blocked rule CRUD (AddRule/RemoveRule/ListRules share
// e.mu), for all tenants of this global engine.
func (e *AlertEngine) Evaluate(ctx context.Context, event *AlertEvent) []*Alert {
	type notification struct {
		alert   *Alert
		actions []AlertAction
	}
	var fired []*Alert
	var pending []notification

	func() {
		e.mu.Lock()
		defer e.mu.Unlock()

		now := time.Now()

		for _, rule := range e.rules {
			if !rule.Enabled {
				continue
			}
			if rule.TenantID != event.TenantID {
				continue
			}
			if !matchesCondition(rule.Condition, event) {
				continue
			}

			// Track match timestamp
			e.counts[rule.ID] = append(e.counts[rule.ID], now)

			// Prune old matches outside window
			windowStart := now.Add(-rule.Window)
			filtered := e.counts[rule.ID][:0]
			for _, ts := range e.counts[rule.ID] {
				if ts.After(windowStart) {
					filtered = append(filtered, ts)
				}
			}
			e.counts[rule.ID] = filtered

			// Check threshold
			if len(e.counts[rule.ID]) >= rule.Threshold {
				alert := &Alert{
					RuleID:   rule.ID,
					RuleName: rule.Name,
					TenantID: rule.TenantID,
					Trigger:  fmt.Sprintf("%s %s %v", rule.Condition.Field, rule.Condition.Operator, rule.Condition.Value),
					Count:    len(e.counts[rule.ID]),
					FiredAt:  now,
				}
				fired = append(fired, alert)
				pending = append(pending, notification{alert: alert, actions: rule.Actions})

				// Reset counter after firing
				e.counts[rule.ID] = nil
			}
		}
	}()

	// Fire notifications outside the lock: a slow/unreachable webhook
	// target must not stall event evaluation or rule administration.
	if e.notifier != nil {
		for _, n := range pending {
			if err := e.notifier.Notify(ctx, n.alert, n.actions); err != nil {
				slog.Error("alert notification failed", "rule", n.alert.RuleName, "error", err)
			}
		}
	}

	return fired
}

// matchesCondition checks if an event matches a condition.
func matchesCondition(cond AlertCondition, event *AlertEvent) bool {
	var val any
	switch cond.Field {
	case "action":
		val = event.Action
	case "user_id":
		val = event.UserID
	case "ip_address":
		val = event.IPAddress
	default:
		if event.Fields != nil {
			val = event.Fields[cond.Field]
		}
	}

	switch cond.Operator {
	case "eq":
		return fmt.Sprintf("%v", val) == fmt.Sprintf("%v", cond.Value)
	case "neq":
		return fmt.Sprintf("%v", val) != fmt.Sprintf("%v", cond.Value)
	case "contains":
		return contains(fmt.Sprintf("%v", val), fmt.Sprintf("%v", cond.Value))
	case "gt":
		return toFloat64(val) > toFloat64(cond.Value)
	case "lt":
		return toFloat64(val) < toFloat64(cond.Value)
	default:
		return false
	}
}

// toFloat64 converts numeric values to float64 for comparison.
func toFloat64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	default:
		f, _ := strconv.ParseFloat(fmt.Sprintf("%v", v), 64)
		return f
	}
}

func contains(s, substr string) bool {
	if substr == "" {
		return true
	}
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// validateAlertWebhookURL prevents SSRF by blocking localhost and
// private/internal IP addresses in alert webhook URLs.
func validateAlertWebhookURL(rawURL string) error {
	// Skip validation in dev/test mode (e.g., httptest.NewServer uses 127.0.0.1).
	if os.Getenv("GGID_DEV_MODE") == "true" || os.Getenv("GGID_ENV") == "dev" || os.Getenv("GGID_ENV") == "test" {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid webhook URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("webhook URL must use http or https")
	}
	host := u.Hostname()
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "0.0.0.0" {
		return fmt.Errorf("webhook URL must not point to localhost")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("webhook URL host could not be resolved: %w", err)
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return fmt.Errorf("webhook URL resolves to internal address %s", ip.String())
		}
	}
	return nil
}
