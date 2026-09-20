package server

import (
	"net/http"
	"sync"
	"time"
)

// directoryHealthIssue represents a data quality issue in the user directory.
type directoryHealthIssue struct {
	Type        string   `json:"type"`
	Severity    string   `json:"severity"`
	Count       int      `json:"count"`
	Description string   `json:"description"`
	Examples    []string `json:"examples,omitempty"`
}

// directoryHealthState carries the shared last-scan timestamp; named
// (not anonymous) so it can carry the locked accessor below (#997 R72).
type directoryHealthState struct {
	sync.RWMutex
	lastChecked string
}

var directoryHealthStore = directoryHealthState{
	lastChecked: time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339),
}

// lastFullScan returns a copy of lastChecked under RLock (#997 R72): the
// two response read sites previously read the shared string with no lock
// while the success path writes it under Lock - a data race on the Go
// string header (ptr+len two machine words) that -race flags on any
// concurrent GET pair. Copy-inside-lock is the package canon.
func (s *directoryHealthState) lastFullScan() string {
	s.RLock()
	defer s.RUnlock()
	return s.lastChecked
}

// GET /api/v1/identity/directory-health
func (h *HTTPHandler) handleDirectoryHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	now := time.Now().UTC()

	// Query real user data from the identity service.
	ctx := r.Context()
	users, err := h.listUsersCapped(ctx) // (R183) PageSize:1000 was clamped to 20 by the repo - health stats ran on a 20-row sample
	if err != nil {
		// Fall back to empty data if service is unavailable.
		writeJSON(w, http.StatusOK, map[string]any{
			"overall_status":      "unknown",
			"health_score":        0,
			"total_users":         0,
			"total_issues":        0,
			"high_severity_count": 0,
			"compliance_issues":   []directoryHealthIssue{},
			"checked_at":          now.Format(time.RFC3339),
			"last_full_scan":      directoryHealthStore.lastFullScan(),
			"error":               "unable to query user directory",
		})
		return
	}

	totalUsers := len(users)
	staleAccounts := 0
	for _, u := range users {
		// Stale: no login in 90+ days.
		if u.LastLoginAt != nil && now.Sub(*u.LastLoginAt) > 90*24*time.Hour {
			staleAccounts++
		}
	}

	// Build issues from real data.
	issues := []directoryHealthIssue{}
	if staleAccounts > 0 {
		issues = append(issues, directoryHealthIssue{
			Type: "stale_accounts", Severity: "medium", Count: staleAccounts,
			Description: "Active accounts with no login in 90+ days",
		})
	}

	// Compute health score from issues.
	totalIssues := 0
	highSeverity := 0
	for _, iss := range issues {
		totalIssues += iss.Count
		if iss.Severity == "high" {
			highSeverity += iss.Count
		}
	}

	healthScore := 100
	for _, iss := range issues {
		switch iss.Severity {
		case "high":
			healthScore -= iss.Count / 100
		case "medium":
			healthScore -= iss.Count / 200
		case "low":
			healthScore -= iss.Count / 500
		}
	}
	if healthScore < 0 {
		healthScore = 0
	}

	overallStatus := "healthy"
	if healthScore < 50 {
		overallStatus = "critical"
	} else if healthScore < 70 {
		overallStatus = "warning"
	} else if healthScore < 90 {
		overallStatus = "fair"
	}

	// Update last checked timestamp.
	directoryHealthStore.Lock()
	directoryHealthStore.lastChecked = now.Format(time.RFC3339)
	directoryHealthStore.Unlock()

	severityCounts := map[string]int{}
	for _, iss := range issues {
		severityCounts[iss.Severity]++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"overall_status":      overallStatus,
		"health_score":        healthScore,
		"total_users":         totalUsers,
		"total_issues":        totalIssues,
		"high_severity_count": highSeverity,
		"compliance_issues":   issues,
		"severity_counts":     severityCounts,
		"checked_at":          now.Format(time.RFC3339),
		"last_full_scan":      directoryHealthStore.lastFullScan(),
	})
}
