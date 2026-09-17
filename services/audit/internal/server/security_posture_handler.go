package httpserver

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	"log/slog"
)

// NIST 800-207 Zero-Trust posture dimensions.
// Each dimension is scored 0-100 (higher = better posture).

// GET /api/v1/audit/security-posture — zero-trust posture score (NIST 800-207)
func (s *HTTPServer) handleSecurityPosture(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID := tenantIDFromRequest(r)

	dimensions, cerr := s.calculatePostureDimensions(tenantID)
	if cerr != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to compute security posture")
		return
	}
	overall := weightedScore(dimensions)
	grade := scoreToGrade(overall)
	recs := generateRecommendations(dimensions)
	findings := generateFindings(dimensions)

	// Persist to history table for trend tracking.
	if s.pool != nil {
		s.savePostureHistory(tenantID, overall, dimensions, grade, findings, recs)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"score":           overall,
		"grade":           grade,
		"model":           "NIST 800-207",
		"dimensions":      dimensions,
		"findings":        findings,
		"recommendations": recs,
		"evaluated_at":    time.Now().UTC().Format(time.RFC3339),
	})
}

// GET /api/v1/audit/security-posture/history
func (s *HTTPServer) handleSecurityPostureHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tenantID := tenantIDFromRequest(r)
	if s.pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"history": []any{}})
		return
	}

	limit := 30
	rows, err := s.pool.Query(r.Context(), `
		SELECT overall_score, identity_score, device_score, network_score,
		       data_score, workload_score, grade, evaluated_at
		FROM zt_posture_history
		WHERE tenant_id = $1 OR $1 = '00000000-0000-0000-0000-000000000000'
		ORDER BY evaluated_at DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		// (#132 R54) a DB failure previously masqueraded as an empty
		// history - the posture dashboard went blind instead of erroring.
		writeJSONError(w, http.StatusInternalServerError, "failed to load posture history")
		return
	}
	defer rows.Close()

	type entry struct {
		Overall   int       `json:"overall"`
		Identity  int       `json:"identity"`
		Device    int       `json:"device"`
		Network   int       `json:"network"`
		Data      int       `json:"data"`
		Workload  int       `json:"workload"`
		Grade     string    `json:"grade"`
		Evaluated time.Time `json:"evaluated_at"`
	}
	var history []entry
	scanSkipped := 0
	for rows.Next() {
		var e entry
		// (#132 R54) the Scan result was discarded - corrupt rows appended
		// zero-value entries to the history. Skip and count instead.
		if err := rows.Scan(&e.Overall, &e.Identity, &e.Device, &e.Network, &e.Data, &e.Workload, &e.Grade, &e.Evaluated); err != nil {
			scanSkipped++
			continue
		}
		history = append(history, e)
	}
	if scanSkipped > 0 {
		log.Printf("security-posture: skipped %d corrupt history rows for tenant %s", scanSkipped, tenantID)
	}
	// (#169 R68) R54 fixed the Query and Scan error paths but a
	// mid-iteration abort still returned the partial history as complete.
	if err := rows.Err(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load posture history")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": history})
}

type postureDimensions struct {
	Identity int `json:"identity_score"`
	Device   int `json:"device_score"`
	Network  int `json:"network_score"`
	Data     int `json:"data_score"`
	Workload int `json:"workload_score"`
}

func (s *HTTPServer) calculatePostureDimensions(tenantID uuid.UUID) (postureDimensions, error) {
	d := postureDimensions{Identity: 100, Device: 100, Network: 100, Data: 100, Workload: 100}

	if s.pool == nil {
		return d, nil
	}
	ctx, cancel := contextWithTimeout(5 * time.Second)
	defer cancel()

	// (#470 R263) fan-out collapse: these 10 counts are fully independent
	// (same tenantID filter, no interdependency) but previously ran as 10
	// serial round-trips per GET (15-100ms+). One multi-subquery SELECT
	// serves them all in 1 RTT. SECURITY (R101 P0): every subquery stays
	// tenant-scoped. (#175-perf R261) Network semantics preserved:
	// action='user.login' AND result='failure' (outcome lives in the
	// separate result column - the old LIKE never matched).
	var totalUsers, mfaUsers, inactiveUsers int
	var activeSessions, revokedToday int
	var failedLogins, uniqueIPs int
	var tamperIssues, openIncidents, highSeverityThreats int
	_ = activeSessions // scanned for completeness; not used in scoring
	// (#502 R289) the Scan error was discarded: a failed/timed-out query
	// left every counter at zero, scoring the tenant a PERFECT posture and
	// persisting that fabricated row to history (compliance false-comfort).
	qerr := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM users WHERE tenant_id = $1 AND deleted_at IS NULL),
			(SELECT count(DISTINCT user_id) FROM mfa_devices WHERE tenant_id = $1 AND enabled=true),
			(SELECT count(*) FROM users WHERE tenant_id = $1 AND deleted_at IS NULL AND (last_login_at < now() - interval '90 days' OR last_login_at IS NULL)),
			(SELECT count(*) FROM sessions WHERE tenant_id = $1 AND revoked_at IS NULL AND expires_at > now()),
			(SELECT count(*) FROM sessions WHERE tenant_id = $1 AND revoked_at IS NOT NULL AND revoked_at > now() - interval '24 hours'),
			(SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'user.login' AND result = 'failure' AND created_at > now() - interval '24 hours'),
			(SELECT count(DISTINCT ip_address) FROM audit_events WHERE tenant_id = $1 AND created_at > now() - interval '24 hours' AND ip_address IS NOT NULL),
			-- (#854 R59) audit_incidents has NO tenant_id column (shape =
			-- id/data JSONB/created_at via EnsureSchema) - the bare-column
			-- predicate 42703'd every request. JSONB predicate + ::text cast
			-- (uuid param) rides the (data->>'tenant_id') expression index.
			(SELECT count(*) FROM audit_incidents WHERE data->>'tenant_id' = $1::text AND data->>'type' = 'tamper_detected' AND data->>'status' = 'open'),
			(SELECT count(*) FROM audit_incidents WHERE data->>'tenant_id' = $1::text AND data->>'status' IN ('open','investigating')),
			(SELECT count(*) FROM audit_incidents WHERE data->>'tenant_id' = $1::text AND data->>'severity' = 'critical' AND data->>'status' = 'open')`,
		tenantID).Scan(&totalUsers, &mfaUsers, &inactiveUsers, &activeSessions,
		&revokedToday, &failedLogins, &uniqueIPs, &tamperIssues,
		&openIncidents, &highSeverityThreats)
	if qerr != nil {
		// Refuse to fabricate: zero counters would score a PERFECT posture
		// and persist that row to history.
		slog.Warn("security posture query failed - refusing to fabricate a perfect score", "error", qerr)
		return postureDimensions{}, qerr
	}

	// --- Identity dimension ---
	if totalUsers > 0 {
		mfaPct := mfaUsers * 100 / totalUsers
		inactivePct := inactiveUsers * 100 / totalUsers
		d.Identity = clampScore(100 - (100-mfaPct)*2/3 - inactivePct/2)
	}

	// --- Device dimension ---
	d.Device = clampScore(100 - revokedToday*3)

	// --- Network dimension ---
	if failedLogins > 10 {
		d.Network = clampScore(100 - (failedLogins-10)*2)
	}
	if uniqueIPs > 50 {
		d.Network -= 5
	}

	// --- Data dimension ---
	d.Data = clampScore(100 - tamperIssues*10)

	// --- Workload dimension ---
	d.Workload = clampScore(100 - openIncidents*5 - highSeverityThreats*10)

	return d, nil
}

func weightedScore(d postureDimensions) int {
	// NIST 800-207 weights: Identity 30%, Device 20%, Network 20%, Data 15%, Workload 15%
	return (d.Identity*30 + d.Device*20 + d.Network*20 + d.Data*15 + d.Workload*15) / 100
}

func scoreToGrade(score int) string {
	switch {
	case score >= 90:
		return "A"
	case score >= 80:
		return "B"
	case score >= 70:
		return "C"
	case score >= 60:
		return "D"
	default:
		return "F"
	}
}

type finding struct {
	Dimension string `json:"dimension"`
	Score     int    `json:"score"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
}

func generateFindings(d postureDimensions) []finding {
	findings := []finding{}
	for _, dim := range []struct {
		name  string
		score int
	}{
		{"identity", d.Identity}, {"device", d.Device},
		{"network", d.Network}, {"data", d.Data}, {"workload", d.Workload},
	} {
		status := "healthy"
		if dim.score < 50 {
			status = "critical"
		} else if dim.score < 70 {
			status = "warning"
		}
		findings = append(findings, finding{
			Dimension: dim.name, Score: dim.score, Status: status,
			Detail: dim.name + " posture score: " + itoa(dim.score) + "/100",
		})
	}
	return findings
}

type recommendation struct {
	Dimension string `json:"dimension"`
	Priority  string `json:"priority"`
	Action    string `json:"action"`
}

func generateRecommendations(d postureDimensions) []recommendation {
	var recs []recommendation
	if d.Identity < 90 {
		recs = append(recs, recommendation{"identity", "high", "Increase MFA adoption — enforce for all users"})
	}
	if d.Device < 70 {
		recs = append(recs, recommendation{"device", "medium", "Review recent session revocations — investigate compromised sessions"})
	}
	if d.Network < 70 {
		recs = append(recs, recommendation{"network", "high", "High failed login rate — consider rate limiting or IP blocking"})
	}
	if d.Data < 70 {
		recs = append(recs, recommendation{"data", "critical", "Audit tamper incidents detected — investigate immediately"})
	}
	if d.Workload < 70 {
		recs = append(recs, recommendation{"workload", "high", "Open security incidents — prioritize remediation"})
	}
	return recs
}

func (s *HTTPServer) savePostureHistory(tenantID uuid.UUID, overall int, d postureDimensions, grade string, findings []finding, recs []recommendation) {
	findingsJSON, _ := json.Marshal(findings)
	recsJSON, _ := json.Marshal(recs)
	// Throttle: only save if last entry is > 1 hour ago
	var lastEval time.Time
	ctx2, cancel2 := contextWithTimeout(3 * time.Second)
	defer cancel2()
	// Throttle-read failure is deliberately tolerated: a zero lastEval makes
	// time.Since() huge, so we fall through and save - the fail-open direction
	// costs one extra history row, never a silent miss.
	_ = s.pool.QueryRow(ctx2,
		`SELECT evaluated_at FROM zt_posture_history WHERE tenant_id = $1 ORDER BY evaluated_at DESC LIMIT 1`,
		tenantID).Scan(&lastEval)
	if time.Since(lastEval) < time.Hour {
		return // already have a recent entry
	}
	ctx3, cancel3 := contextWithTimeout(3 * time.Second)
	defer cancel3()
	if _, err := s.pool.Exec(ctx3,
		`INSERT INTO zt_posture_history (tenant_id, overall_score, identity_score, device_score, network_score, data_score, workload_score, grade, findings, recommendations)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		tenantID, overall, d.Identity, d.Device, d.Network, d.Data, d.Workload, grade, string(findingsJSON), string(recsJSON)); err != nil {
		// (#sa-199 R268) A lost posture snapshot must not be silent: the GET's
		// computed result is still returned, but trend-tracking degradation is
		// logged loudly instead of vanishing.
		log.Printf("[WARN] posture history insert failed (tenant %s): %v", tenantID, err)
	}
	// (#854 R59) retention: zt_posture_history had no prune anywhere - with
	// the 1h throttle it grows ~24 rows/tenant/day forever. Cap each tenant
	// at the most recent 500 entries (the trend endpoint reads LIMIT 30).
	if _, derr := s.pool.Exec(ctx3,
		`DELETE FROM zt_posture_history WHERE tenant_id = $1 AND id NOT IN (SELECT id FROM zt_posture_history WHERE tenant_id = $1 ORDER BY evaluated_at DESC LIMIT 500)`,
		tenantID); derr != nil {
		log.Printf("[WARN] posture history prune failed (tenant %s): %v", tenantID, derr)
	}
}

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}
func clampScore(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
func itoa(i int) string { return string(rune('0'+i/10)) + string(rune('0'+i%10)) }
