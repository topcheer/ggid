package outbound

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SyncSchedule defines how often and what to sync for a target.
type SyncSchedule struct {
	TenantID   string        `json:"tenant_id"`
	TargetID   string        `json:"target_id"`
	TargetName string        `json:"target_name"`
	Interval   time.Duration `json:"interval"` // e.g. 5m, 15m, 1h
	Enabled    bool          `json:"enabled"`
	LastSyncAt time.Time     `json:"last_sync_at"`
	NextSyncAt time.Time     `json:"next_sync_at"`
}

// Scheduler periodically pushes GGID users to SCIM targets.
type Scheduler struct {
	client    *Client
	pool      *pgxpool.Pool
	schedules map[string]*SyncSchedule // target name → schedule
	mu        sync.RWMutex             // protects schedules map (nil-pool mode)
	stopCh    chan struct{}
	stopOnce  sync.Once // prevents double-close panic
}

// NewScheduler creates a SCIM outbound sync scheduler.
func NewScheduler(client *Client, pool *pgxpool.Pool) *Scheduler {
	return &Scheduler{
		client:    client,
		pool:      pool,
		schedules: make(map[string]*SyncSchedule),
		stopCh:    make(chan struct{}),
	}
}

// EnsureSchema creates the schedule table.
func (s *Scheduler) EnsureSchema(ctx context.Context) error {
	if s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS scim_sync_schedules (
			tenant_id UUID NOT NULL,
			target_name TEXT NOT NULL,
			target_id TEXT NOT NULL,
			interval_seconds INT NOT NULL DEFAULT 300,
			enabled BOOLEAN NOT NULL DEFAULT true,
			last_sync_at TIMESTAMPTZ,
			next_sync_at TIMESTAMPTZ,
			updated_at TIMESTAMPTZ DEFAULT now(),
			PRIMARY KEY (tenant_id, target_name)
		);
	`)
	return err
}

// SetSchedule configures a sync schedule for a target.
func (s *Scheduler) SetSchedule(ctx context.Context, schedule *SyncSchedule) error {
	if schedule.TenantID == "" {
		return fmt.Errorf("tenant_id is required")
	}
	if s.pool != nil {
		_, err := s.pool.Exec(ctx,
			`INSERT INTO scim_sync_schedules (tenant_id, target_name, target_id, interval_seconds, enabled, next_sync_at, updated_at)
				 VALUES ($1, $2, $3, $4, $5, $6, now())
				 ON CONFLICT (tenant_id, target_name) DO UPDATE SET
				   target_id = EXCLUDED.target_id,
				   interval_seconds = EXCLUDED.interval_seconds,
				   enabled = EXCLUDED.enabled,
				   next_sync_at = EXCLUDED.next_sync_at,
				   updated_at = now()`,
			schedule.TenantID, schedule.TargetName, schedule.TargetID, int(schedule.Interval.Seconds()),
			schedule.Enabled, schedule.NextSyncAt)
		if err != nil {
			return err
		}
	}
	key := schedule.TenantID + ":" + schedule.TargetName
	s.mu.Lock()
	s.schedules[key] = schedule
	s.mu.Unlock()
	return nil
}

// ListSchedules returns all configured sync schedules.
func (s *Scheduler) ListSchedules(ctx context.Context) ([]*SyncSchedule, error) {
	if s.pool == nil {
		var result []*SyncSchedule
		s.mu.RLock()
		for _, sched := range s.schedules {
			result = append(result, sched)
		}
		s.mu.RUnlock()
		return result, nil
	}

	rows, err := s.pool.Query(ctx,
		`SELECT tenant_id, target_name, target_id, interval_seconds, enabled,
		        COALESCE(last_sync_at, 'epoch'), COALESCE(next_sync_at, 'epoch')
		 FROM scim_sync_schedules ORDER BY target_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*SyncSchedule
	for rows.Next() {
		var sched SyncSchedule
		var intervalSecs int
		if err := rows.Scan(&sched.TenantID, &sched.TargetName, &sched.TargetID, &intervalSecs,
			&sched.Enabled, &sched.LastSyncAt, &sched.NextSyncAt); err != nil {
			continue
		}
		sched.Interval = time.Duration(intervalSecs) * time.Second
		result = append(result, &sched)
	}
	return result, rows.Err()
}

// Start begins the scheduler loop. It runs until Stop is called.
// The ticker interval controls how often schedules are checked.
func (s *Scheduler) Start(ctx context.Context, checkInterval time.Duration) {
	if checkInterval <= 0 {
		checkInterval = 30 * time.Second
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	slog.Info("SCIM outbound scheduler started", "check_interval", checkInterval)

	for {
		select {
		case <-ctx.Done():
			slog.Info("SCIM outbound scheduler stopped (context cancelled)")
			return
		case <-s.stopCh:
			slog.Info("SCIM outbound scheduler stopped")
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

// Stop signals the scheduler to exit.
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
}

// tick checks all schedules and runs due syncs.
func (s *Scheduler) tick(ctx context.Context) {
	schedules, err := s.ListSchedules(ctx)
	if err != nil {
		slog.Warn("SCIM scheduler: failed to list schedules", "error", err)
		return
	}

	now := time.Now()
	for _, sched := range schedules {
		if !sched.Enabled {
			continue
		}
		if sched.NextSyncAt.IsZero() || now.After(sched.NextSyncAt) {
			slog.Info("SCIM scheduler: syncing target",
				"target", sched.TargetName, "target_id", sched.TargetID,
				"tenant_id", sched.TenantID)
			if err := s.syncTarget(ctx, sched); err != nil {
				slog.Warn("SCIM scheduler: sync failed",
					"target", sched.TargetName, "error", err)
			}
			s.mu.Lock()
			sched.LastSyncAt = now
			sched.NextSyncAt = now.Add(sched.Interval)
			s.mu.Unlock()
			s.updateScheduleStatus(ctx, sched)
		}
	}
}

// syncTarget performs a full user sync to one SCIM target.
func (s *Scheduler) syncTarget(ctx context.Context, sched *SyncSchedule) error {
	if s.client == nil {
		return fmt.Errorf("SCIM client not configured")
	}

	// Fetch users that need syncing from the GGID users table.
	// In production this queries the identity service; here we fetch from DB directly.
	if s.pool == nil {
		return nil
	}

	// (#63 R31) Full-coverage keyset pagination. Previously a hardcoded
	// OFFSET 0 meant only the 500 most-recently-updated users were ever
	// pushed - everyone outside that window silently never synced, and the
	// same 500 were re-pushed every cycle. Cursor on id (not updated_at)
	// stays stable while rows mutate mid-sync.
	const batch = 500
	cursor := "00000000-0000-0000-0000-000000000000"
	synced := 0
	failed := 0
	for {
		rows, err := s.pool.Query(ctx,
			`SELECT id, username, COALESCE(display_name, username), COALESCE(email, ''), active
			 FROM users WHERE tenant_id = $1 AND id > $2::uuid
			 ORDER BY id ASC
			 LIMIT $3`,
			sched.TenantID, cursor, batch)
		if err != nil {
			return fmt.Errorf("failed to query users: %w", err)
		}

		got := 0
		for rows.Next() {
			var user GGIDUser
			if err := rows.Scan(&user.ID, &user.UserName, &user.DisplayName, &user.Email, &user.Active); err != nil {
				continue
			}
			got++
			cursor = user.ID

			// Determine operation: create or update.
			// For simplicity, we try create first; if user exists (409), we update.
			op := OpCreateUser
			// (#536 S1 R315) the guard used to require err != nil AND
			// logEntry != nil AND logEntry.Error != "" - a failed push with a
			// nil logEntry or an empty Error string fell through to synced++
			// (failed counted as synced). Any error now takes the retry path.
			_, err := s.client.Execute(ctx, sched.TargetName, op, user)
			if err != nil {
				// Try update if create failed (user might already exist)
				_, updateErr := s.client.Execute(ctx, sched.TargetName, OpUpdateUser, user)
				if updateErr != nil {
					failed++
					continue
				}
			}
			synced++
		}
		rows.Close()

		if got < batch {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	slog.Info("SCIM sync complete",
		"target", sched.TargetName, "tenant_id", sched.TenantID,
		"synced", synced, "failed", failed)
	return nil
}

// updateScheduleStatus persists last_sync_at and next_sync_at.
func (s *Scheduler) updateScheduleStatus(ctx context.Context, sched *SyncSchedule) {
	if s.pool == nil {
		return
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE scim_sync_schedules SET last_sync_at = $1, next_sync_at = $2, updated_at = now()
		 WHERE tenant_id = $3 AND target_name = $4`,
		sched.LastSyncAt, sched.NextSyncAt, sched.TenantID, sched.TargetName)
	if err != nil {
		slog.Warn("SCIM scheduler: failed to update schedule status", "error", err)
	}
}
