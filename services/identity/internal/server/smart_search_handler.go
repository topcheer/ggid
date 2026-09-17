package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ggid/ggid/services/identity/internal/domain"
)

// searchResult represents a ranked search result.
type searchResult struct {
	ID          string  `json:"id"`
	Username    string  `json:"username"`
	Email       string  `json:"email"`
	DisplayName string  `json:"display_name"`
	Status      string  `json:"status"`
	MatchType   string  `json:"match_type"` // username_exact, username_prefix, email_domain, name_contains, phone_match
	Score       float64 `json:"score"`
}

// GET /api/v1/users/smart-search?q=X&limit=10
// Ranked search across username, email, display_name, phone.
// listUsersCapped accumulates the full user corpus for corpus-wide
// computations (smart search, directory health) by paging with the repo's
// VALID page size: the repo silently clamps PageSize>100 back to 20
// (pg_repo.go:382-384), so the old single `PageSize: 1000` request fetched
// only 20 rows while the callers believed they had everything. We page at
// 100 until a short page or the repo-reported total, hard-capped at 1000
// users to bound memory.
func (h *HTTPHandler) listUsersCapped(ctx context.Context) ([]*domain.User, error) {
	const (
		pageSize = 100 // must stay <= the repo clamp
		maxUsers = 1000
	)
	var all []*domain.User
	for offset := 0; len(all) < maxUsers; offset += pageSize {
		result, err := h.svc.ListUsers(ctx, &domain.ListUsersFilter{PageSize: pageSize, Offset: offset})
		if err != nil {
			return nil, err
		}
		if result == nil || len(result.Users) == 0 {
			break
		}
		all = append(all, result.Users...)
		if result.Total > 0 && len(all) >= result.Total {
			break
		}
		if len(result.Users) < pageSize {
			break // short page: corpus exhausted
		}
	}
	if len(all) > maxUsers {
		all = all[:maxUsers]
	}
	return all, nil
}

func (h *HTTPHandler) handleSmartSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		writeJSONError(w, http.StatusBadRequest, "q query parameter is required")
		return
	}

	limit := 10
	if l := r.URL.Query().Get("limit"); l != "" {
		var n int
		_, _ = fmt.Sscanf(l, "%d", &n)
		if n > 0 && n <= 100 {
			limit = n
		}
	}

	queryLower := strings.ToLower(query)

	// Use the identity service to list users, then score them
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	// (#503 R291) the search predicate is now pushed down into SQL (repo
	// ListUsers Search: username/email/display_name/phone ILIKE), so a
	// single capped page of CANDIDATES replaces the old full-corpus pull
	// (listUsersCapped paged up to 1000 users per request only to filter
	// them in Go). Scoring/ranking semantics unchanged; directory_health
	// still uses listUsersCapped for its genuine corpus-wide stats.
	result, err := h.svc.ListUsers(ctx, &domain.ListUsersFilter{
		PageSize: 100, Offset: 0, Search: query,
	})
	if err != nil || result == nil {
		// (#852 R58, #307 pattern) DB fault must not be indistinguishable
		// from a genuinely empty result set - degrading to an empty 200 is
		// fine, but only with a log record.
		slog.Warn("smart search PG read failed - degrading to empty results", "error", err, "source", "pg-degraded")
		writeJSON(w, http.StatusOK, map[string]any{
			"query":   query,
			"results": []searchResult{},
			"total":   0,
		})
		return
	}

	var scored []searchResult
	for _, u := range result.Users {
		var matchType string
		var score float64

		usernameLower := strings.ToLower(u.Username)
		emailLower := strings.ToLower(u.Email)
		displayLower := strings.ToLower(u.DisplayName)

		// Exact username match — highest score
		if usernameLower == queryLower {
			matchType = "username_exact"
			score = 100.0
		} else if strings.HasPrefix(usernameLower, queryLower) {
			matchType = "username_prefix"
			score = 85.0
		} else if strings.Contains(usernameLower, queryLower) {
			matchType = "username_contains"
			score = 70.0
		} else if emailLower == queryLower {
			matchType = "email_exact"
			score = 95.0
		} else if strings.HasPrefix(emailLower, queryLower) {
			matchType = "email_prefix"
			score = 80.0
		} else if strings.Contains(emailLower, queryLower) {
			// Check if matching email domain
			if strings.HasPrefix(queryLower, "@") {
				matchType = "email_domain"
				score = 65.0
			} else {
				matchType = "email_contains"
				score = 60.0
			}
		} else if displayLower != "" && strings.Contains(displayLower, queryLower) {
			matchType = "name_contains"
			score = 55.0
		} else if u.Phone != "" && strings.Contains(u.Phone, query) {
			matchType = "phone_match"
			score = 50.0
		} else {
			continue // No match
		}

		// Boost score for exact word boundary matches
		if matchType == "name_contains" || matchType == "username_contains" {
			words := strings.Fields(displayLower)
			for _, word := range words {
				if word == queryLower {
					score += 10
					break
				}
			}
		}

		// Penalty for inactive users
		if string(u.Status) != "active" {
			score -= 15
		}

		scored = append(scored, searchResult{
			ID:          u.ID.String(),
			Username:    u.Username,
			Email:       u.Email,
			DisplayName: u.DisplayName,
			Status:      string(u.Status),
			MatchType:   matchType,
			Score:       score,
		})
	}

	// Sort by score descending (simple bubble sort for small lists)
	for i := 0; i < len(scored); i++ {
		for j := i + 1; j < len(scored); j++ {
			if scored[j].Score > scored[i].Score {
				scored[i], scored[j] = scored[j], scored[i]
			}
		}
	}

	// (R183 sa-113 V4 residual) 'total' must be the MATCH count, not the
	// returned-page length: it was computed after truncation, so a generic
	// paginator always saw exactly one page and could never discover
	// overflow. Capture the pre-truncation count first.
	totalMatches := len(scored)

	// Apply limit
	if len(scored) > limit {
		scored = scored[:limit]
	}

	// Group by match type for summary
	matchTypeSummary := map[string]int{}
	for _, s := range scored {
		matchTypeSummary[s.MatchType]++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"query":              query,
		"results":            scored,
		"total":              totalMatches,
		"match_type_summary": matchTypeSummary,
	})
}
