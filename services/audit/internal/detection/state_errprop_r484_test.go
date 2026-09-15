package detection

// (R484 sa-56 F3) pin: state-store failures must propagate, never be
// silently read as "no history". The dropped-error direction had two live
// failure modes: TokenTheft (Critical) silently disabled while Redis is
// down, and first-time-consent firing a false high-risk alert on EVERY
// risky-scope authorization.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/google/uuid"
)

type failStateStore struct{}

func (failStateStore) AddEvent(context.Context, string, int64, string, time.Duration) error {
	return errors.New("store down")
}
func (failStateStore) EventsSince(context.Context, string, int64) ([]string, error) {
	return nil, errors.New("store down")
}
func (failStateStore) Incr(context.Context, string, time.Duration) (int64, error) {
	return 0, errors.New("store down")
}

func r484Evt() *domain.AuditEvent {
	actor := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	return &domain.AuditEvent{
		ID:        uuid.New(),
		TenantID:  uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		ActorID:   &actor,
		Action:    "oauth.consent.grant",
		Result:    "success",
		CreatedAt: time.Now().UTC(),
		IPAddress: "203.0.113.9",
		Metadata:  map[string]any{"client_id": "app-r484", "scopes": "admin"},
	}
}

func TestStateStoreErrorsPropagate_R484(t *testing.T) {
	cfg := domain.RuleConfig{}
	// consent-phishing rule: store failure must surface as an error, not
	// as "len(events)==0 -> fire high-risk alert".
	if _, err := (&ConsentPhishingRule{}).Evaluate(context.Background(), r484Evt(), failStateStore{}, cfg); err == nil {
		t.Fatal("consent-phishing must propagate state errors (was: silent false alert per grant)")
	}
	// token-theft rule: same canon - an empty read disables the detector.
	if _, err := (&TokenTheftRule{}).Evaluate(context.Background(), r484Evt(), failStateStore{}, cfg); err == nil {
		t.Fatal("token-theft must propagate state errors (was: detector silently off)")
	}
}
