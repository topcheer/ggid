package httpserver

// (#992 R70) pins for the alert-stack double silent-failure:
//  1. rules read back from JSONB carry float64 numbers — the old .(int)
//     assertion always failed and reset threshold/window to the 5/5 default;
//  2. severityRank lacked "high" while the rule whitelist accepts it, so
//     high-severity alerts were silently dropped before notification;
//  3. an invalid min_severity on the config PUT silently kept the old value
//     while answering 200 "updated".

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

// Leg 1: a rule with JSONB-shaped float64 threshold=100/window=60 must NOT
// trigger when only 10 events exist (pre-fix: threshold silently became 5
// and 10 >= 5 fired a false alert with threshold=5 in the payload).
func TestAlertEvaluate_Float64ThresholdNotReset_r992(t *testing.T) {
	events := make([]*domain.AuditEvent, 10)
	for i := range events {
		events[i] = &domain.AuditEvent{ID: uuid.New(), TenantID: testTenantID, Action: "login"}
	}
	srv := newTestServer(events, nil)

	// JSONB read-back shape: numbers decode as float64.
	rule := map[string]any{
		"id":             "rule-1",
		"name":           "brute force",
		"action":         "login",
		"severity":       "high",
		"threshold":      float64(100),
		"window_minutes": float64(60),
	}

	alert, err := srv.evaluateRule(httptest.NewRequest("GET", "/api/v1/audit/alerts/evaluate", nil), rule, testTenantID, time.Now().UTC().Add(-time.Hour))
	if err != nil {
		t.Fatalf("evaluateRule returned error: %v", err)
	}
	if alert != nil {
		t.Fatalf("10 events must NOT trigger a threshold=100 rule — got alert (threshold was silently reset to 5): %+v", alert["threshold"])
	}
}

// Leg 2: severity=high must dispatch when min_severity=warning (pre-fix:
// severityRank["high"]==0 < 2 dropped every high alert with no log). The
// email leg prints a [ALERT EMAIL] marker; the webhook leg rejects loopback
// URLs (validateWebhookURL), so stdout capture is the observable here.
func TestDispatchAlert_HighSeverityNotDropped_r992(t *testing.T) {
	old := os.Stdout
	rpipe, wpipe, _ := os.Pipe()
	os.Stdout = wpipe

	alertCfg.mu.Lock()
	alertCfg.enabled = true
	alertCfg.webhookURL = ""
	alertCfg.emailTo = "soc@example.com"
	alertCfg.minSeverity = "warning"
	alertCfg.mu.Unlock()
	defer func() {
		alertCfg.mu.Lock()
		alertCfg.enabled = false
		alertCfg.webhookURL = ""
		alertCfg.emailTo = ""
		alertCfg.minSeverity = "warning"
		alertCfg.mu.Unlock()
		os.Stdout = old
	}()

	srv := newTestServer(nil, nil)
	srv.dispatchAlert(map[string]any{"severity": "high", "rule_id": "r", "tenant_id": testTenantID.String()})

	time.Sleep(100 * time.Millisecond) // let the async email goroutine print
	wpipe.Close()
	os.Stdout = old
	out, _ := io.ReadAll(rpipe)
	if !strings.Contains(string(out), "[ALERT EMAIL]") {
		t.Fatalf("severity=high alert was dropped under min_severity=warning (severityRank missing rank); stdout: %q", string(out))
	}
}

// Leg 3: invalid min_severity on the config PUT must be an honest 400
// (pre-fix: silently skipped, answered 200 "updated" while keeping the old
// value).
func TestAlertConfig_InvalidMinSeverity400_r992(t *testing.T) {
	srv := newTestServer(nil, nil)
	w := doRequest(srv, "PUT", "/api/v1/audit/alerts/config", `{"min_severity":"bogus"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid min_severity must be 400, got %d (body: %s)", w.Code, w.Body.String())
	}
}
