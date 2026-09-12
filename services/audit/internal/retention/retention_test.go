package retention

import (
	"context"
	"errors"
	"github.com/google/uuid"
	"testing"
	"time"
)

// mockDeleter implements EventDeleter for testing.
type mockDeleter struct {
	events       []time.Time // timestamps of events
	deleteOldErr error
	countErr     error
	deleteExErr  error
}

func (m *mockDeleter) DeleteOlderThan(_ context.Context, _ uuid.UUID, before time.Time) (int64, error) {
	if m.deleteOldErr != nil {
		return 0, m.deleteOldErr
	}
	var deleted int64
	for _, ts := range m.events {
		if ts.Before(before) {
			deleted++
		}
	}
	return deleted, nil
}

func (m *mockDeleter) Count(_ context.Context) (int64, error) {
	if m.countErr != nil {
		return 0, m.countErr
	}
	return int64(len(m.events)), nil
}

func (m *mockDeleter) DeleteExcess(_ context.Context, _ uuid.UUID, keep int64) (int64, error) {
	if m.deleteExErr != nil {
		return 0, m.deleteExErr
	}
	if int64(len(m.events)) <= keep {
		return 0, nil
	}
	return int64(len(m.events)) - keep, nil
}

// 1. TestApply_Disabled
func TestApply_Disabled(t *testing.T) {
	p := &RetentionPolicy{TenantID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), Enabled: false}
	d := &mockDeleter{events: []time.Time{time.Now()}}
	r, err := p.Apply(context.Background(), d)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.TotalDeleted != 0 {
		t.Fatalf("expected 0 deleted for disabled policy, got %d", r.TotalDeleted)
	}
}

// 2. TestApply_AgeBased
func TestApply_AgeBased(t *testing.T) {
	now := time.Now()
	p := &RetentionPolicy{
		TenantID: uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		MaxAge:   30 * 24 * time.Hour,
		Enabled:  true,
	}
	d := &mockDeleter{
		events: []time.Time{
			now.Add(-10 * 24 * time.Hour),  // 10 days old — keep
			now.Add(-50 * 24 * time.Hour),  // 50 days old — delete
			now.Add(-100 * 24 * time.Hour), // 100 days old — delete
		},
	}
	r, err := p.Apply(context.Background(), d)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.DeletedByAge != 2 {
		t.Fatalf("expected 2 deleted by age, got %d", r.DeletedByAge)
	}
}

// 3. TestApply_CountBased
func TestApply_CountBased(t *testing.T) {
	now := time.Now()
	p := &RetentionPolicy{
		TenantID:  uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		MaxEvents: 2,
		Enabled:   true,
	}
	d := &mockDeleter{
		events: []time.Time{now, now, now, now, now}, // 5 events
	}
	r, err := p.Apply(context.Background(), d)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.DeletedByCount != 3 {
		t.Fatalf("expected 3 deleted by count, got %d", r.DeletedByCount)
	}
}

// 4. TestApply_BothAgeAndCount
func TestApply_BothAgeAndCount(t *testing.T) {
	now := time.Now()
	p := &RetentionPolicy{
		TenantID:  uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		MaxAge:    30 * 24 * time.Hour,
		MaxEvents: 2,
		Enabled:   true,
	}
	d := &mockDeleter{
		events: []time.Time{
			now,
			now.Add(-50 * 24 * time.Hour),
			now.Add(-100 * 24 * time.Hour),
		},
	}
	r, err := p.Apply(context.Background(), d)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r.DeletedByAge != 2 {
		t.Fatalf("expected 2 by age, got %d", r.DeletedByAge)
	}
	if r.TotalDeleted < 2 {
		t.Fatalf("expected total >=2, got %d", r.TotalDeleted)
	}
}

// 5. TestApply_DeleteOlderError
func TestApply_DeleteOlderError(t *testing.T) {
	p := &RetentionPolicy{TenantID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), MaxAge: time.Hour, Enabled: true}
	d := &mockDeleter{deleteOldErr: errors.New("db error")}
	_, err := p.Apply(context.Background(), d)
	if err == nil {
		t.Fatal("expected error")
	}
}

// 6. TestApply_CountError
func TestApply_CountError(t *testing.T) {
	p := &RetentionPolicy{TenantID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), MaxEvents: 10, Enabled: true}
	d := &mockDeleter{countErr: errors.New("count failed")}
	_, err := p.Apply(context.Background(), d)
	if err == nil {
		t.Fatal("expected error")
	}
}

// 7. TestNewDefaultPolicy
func TestNewDefaultPolicy(t *testing.T) {
	p := NewDefaultPolicy()
	if !p.Enabled {
		t.Fatal("expected enabled")
	}
	if p.MaxAge != 90*24*time.Hour {
		t.Fatalf("expected 90 days, got %v", p.MaxAge)
	}
	if p.MaxEvents != 0 {
		t.Fatal("expected 0 max events")
	}
}

// 8. TestNewDaysPolicy
func TestNewDaysPolicy(t *testing.T) {
	p := NewDaysPolicy(30)
	if p.MaxAge != 30*24*time.Hour {
		t.Fatalf("expected 30 days, got %v", p.MaxAge)
	}
}

// (#536 S3 R315) the final post-run Count failure stays non-fatal (nil
// error) - but it now logs a WARNING instead of silently leaving Remaining
// at zero. Pin the non-fatal half; the warning is human-visible diagnostics.
func TestApply_FinalCountErrorStaysNonFatal_R315(t *testing.T) {
	deleter := &mockDeleter{
		events:   []time.Time{time.Now().Add(-48 * time.Hour)},
		countErr: errors.New("count exploded"),
	}
	// Age-only policy: the failing Count is only reached at the final
	// remaining-stats step (MaxEvents==0 skips the phase-2 Count).
	p := RetentionPolicy{TenantID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), MaxAge: 24 * time.Hour, MaxEvents: 0, Enabled: true}
	result, err := p.Apply(context.Background(), deleter)
	if err != nil {
		t.Fatalf("final Count error must stay non-fatal, got %v (#536 S3 R315)", err)
	}
	if result.DeletedByAge == 0 {
		t.Fatalf("age phase must have deleted the expired event (#536 S3 R315)")
	}
	if result.Remaining != 0 {
		t.Fatalf("Remaining must stay zero when the count fails, got %d (#536 S3 R315)", result.Remaining)
	}
}
