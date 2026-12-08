package alerting

import (
	"context"
	"testing"
	"time"
)

type mockNotifier struct {
	alerts []*Alert
}

func (m *mockNotifier) Notify(_ context.Context, alert *Alert, _ []AlertAction) error {
	m.alerts = append(m.alerts, alert)
	return nil
}

func newTestEngine() (*AlertEngine, *mockNotifier) {
	n := &mockNotifier{}
	return NewAlertEngine(n), n
}

// 1. TestEvaluate_SingleMatch
func TestEvaluate_SingleMatch(t *testing.T) {
	engine, notifier := newTestEngine()
	engine.AddRule(&AlertRule{
		ID: "r1", TenantID: "t1", Enabled: true,
		Condition: AlertCondition{Field: "action", Operator: "eq", Value: "login.failed"},
		Threshold: 1, Window: time.Minute,
		Actions: []AlertAction{{Type: "webhook", Target: "http://example.com/hook"}},
	})

	alerts := engine.Evaluate(context.Background(), &AlertEvent{
		TenantID: "t1", Action: "login.failed",
	})
	if len(alerts) != 1 {
		t.Fatalf("expected 1 alert, got %d", len(alerts))
	}
	if len(notifier.alerts) != 1 {
		t.Fatalf("expected 1 notification, got %d", len(notifier.alerts))
	}
}

// 2. TestEvaluate_NoMatch
func TestEvaluate_NoMatch(t *testing.T) {
	engine, _ := newTestEngine()
	engine.AddRule(&AlertRule{
		ID: "r1", TenantID: "t1", Enabled: true,
		Condition: AlertCondition{Field: "action", Operator: "eq", Value: "login.failed"},
		Threshold: 1, Window: time.Minute,
	})

	alerts := engine.Evaluate(context.Background(), &AlertEvent{
		TenantID: "t1", Action: "login.success",
	})
	if len(alerts) != 0 {
		t.Fatalf("expected 0 alerts, got %d", len(alerts))
	}
}

// 3. TestEvaluate_ThresholdNotMet
func TestEvaluate_ThresholdNotMet(t *testing.T) {
	engine, notifier := newTestEngine()
	engine.AddRule(&AlertRule{
		ID: "r1", TenantID: "t1", Enabled: true,
		Condition: AlertCondition{Field: "action", Operator: "eq", Value: "login.failed"},
		Threshold: 3, Window: time.Minute,
	})

	engine.Evaluate(context.Background(), &AlertEvent{TenantID: "t1", Action: "login.failed"})
	engine.Evaluate(context.Background(), &AlertEvent{TenantID: "t1", Action: "login.failed"})

	if len(notifier.alerts) != 0 {
		t.Fatalf("expected 0 alerts before threshold, got %d", len(notifier.alerts))
	}
}

// 4. TestEvaluate_ThresholdMet
func TestEvaluate_ThresholdMet(t *testing.T) {
	engine, notifier := newTestEngine()
	engine.AddRule(&AlertRule{
		ID: "r1", TenantID: "t1", Enabled: true,
		Condition: AlertCondition{Field: "action", Operator: "eq", Value: "login.failed"},
		Threshold: 3, Window: time.Minute,
	})

	for i := 0; i < 3; i++ {
		engine.Evaluate(context.Background(), &AlertEvent{TenantID: "t1", Action: "login.failed"})
	}
	if len(notifier.alerts) != 1 {
		t.Fatalf("expected 1 alert, got %d", len(notifier.alerts))
	}
	if notifier.alerts[0].Count != 3 {
		t.Fatalf("expected count 3, got %d", notifier.alerts[0].Count)
	}
}

// 5. TestEvaluate_TenantIsolation
func TestEvaluate_TenantIsolation(t *testing.T) {
	engine, _ := newTestEngine()
	engine.AddRule(&AlertRule{
		ID: "r1", TenantID: "t1", Enabled: true,
		Condition: AlertCondition{Field: "action", Operator: "eq", Value: "login.failed"},
		Threshold: 1, Window: time.Minute,
	})

	alerts := engine.Evaluate(context.Background(), &AlertEvent{
		TenantID: "t2", Action: "login.failed",
	})
	if len(alerts) != 0 {
		t.Fatal("expected 0 alerts for different tenant")
	}
}

// 6. TestEvaluate_DisabledRule
func TestEvaluate_DisabledRule(t *testing.T) {
	engine, notifier := newTestEngine()
	engine.AddRule(&AlertRule{
		ID: "r1", TenantID: "t1", Enabled: false,
		Condition: AlertCondition{Field: "action", Operator: "eq", Value: "login.failed"},
		Threshold: 1, Window: time.Minute,
	})

	alerts := engine.Evaluate(context.Background(), &AlertEvent{
		TenantID: "t1", Action: "login.failed",
	})
	if len(alerts) != 0 || len(notifier.alerts) != 0 {
		t.Fatal("disabled rule should not fire")
	}
}

// 7. TestAddRemoveRule
func TestAddRemoveRule(t *testing.T) {
	engine, _ := newTestEngine()
	rule := &AlertRule{ID: "r1", TenantID: "t1", Enabled: true, Threshold: 1, Window: time.Minute}
	engine.AddRule(rule)

	if len(engine.ListRules("t1")) != 1 {
		t.Fatal("expected 1 rule")
	}

	engine.RemoveRule("r1")
	if len(engine.ListRules("t1")) != 0 {
		t.Fatal("expected 0 rules after remove")
	}
}

// 8. TestResetAfterFire
func TestResetAfterFire(t *testing.T) {
	engine, notifier := newTestEngine()
	engine.AddRule(&AlertRule{
		ID: "r1", TenantID: "t1", Enabled: true,
		Condition: AlertCondition{Field: "action", Operator: "eq", Value: "x"},
		Threshold: 2, Window: time.Minute,
	})

	engine.Evaluate(context.Background(), &AlertEvent{TenantID: "t1", Action: "x"})
	engine.Evaluate(context.Background(), &AlertEvent{TenantID: "t1", Action: "x"})
	// Should fire once
	if len(notifier.alerts) != 1 {
		t.Fatalf("expected 1 alert, got %d", len(notifier.alerts))
	}

	// Next single event should not fire (counter reset)
	engine.Evaluate(context.Background(), &AlertEvent{TenantID: "t1", Action: "x"})
	if len(notifier.alerts) != 1 {
		t.Fatalf("expected still 1 alert after reset, got %d", len(notifier.alerts))
	}
}

// (#199 R78) notifications must fire OUTSIDE the engine lock: the old code
// called Notify synchronously under e.mu, so one slow webhook stalled the
// serial NATS ingest callback and rule CRUD for all tenants. A blocking
// notifier must not prevent ListRules from completing.
func TestEvaluate_SlowNotifierDoesNotBlockRules(t *testing.T) {
	release := make(chan struct{})
	blocking := &blockingNotifier{release: release}
	e := NewAlertEngine(blocking)
	e.AddRule(&AlertRule{
		ID: "r-slow", TenantID: "t1", Enabled: true, Threshold: 1, Window: time.Minute,
		Condition: AlertCondition{Field: "event_type", Operator: "eq", Value: "login_failed"},
	})

	fired := make(chan []*Alert, 1)
	go func() {
		fired <- e.Evaluate(context.Background(), &AlertEvent{TenantID: "t1", Fields: map[string]any{"event_type": "login_failed"}})
	}()

	// While the notifier blocks on the fired alert, rule administration
	// (shared e.mu) must still succeed promptly.
	listDone := make(chan struct{})
	go func() { _ = e.ListRules("t1"); close(listDone) }()
	select {
	case <-listDone:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("#199: ListRules blocked behind a slow webhook notification - Notify is still under the engine lock")
	}

	// Unblock and verify the alert still fired.
	close(release)
	select {
	case alerts := <-fired:
		if len(alerts) != 1 {
			t.Errorf("expected 1 fired alert, got %d", len(alerts))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Evaluate did not return after notifier release")
	}
}

type blockingNotifier struct{ release chan struct{} }

func (b *blockingNotifier) Notify(ctx context.Context, alert *Alert, actions []AlertAction) error {
	<-b.release
	return nil
}
