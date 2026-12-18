package server

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/ggid/ggid/services/identity/internal/domain"
)

// GET /api/v1/users/search?q=X&status=active&org=Y&role=Z&last_login_before=W
func (h *HTTPHandler) handleUserSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	q := r.URL.Query()
	query := q.Get("q")
	status := q.Get("status")
	// (#362 R171) page/page_size used to be SILENTLY ignored here (only
	// limit/offset were read) - a client paging uniformly with the /users
	// dialect always got the first 20 rows. Accept both dialects: explicit
	// limit/offset wins, else derive from page/page_size.
	limitStr := q.Get("limit")
	offsetStr := q.Get("offset")
	if limitStr == "" && q.Get("page_size") != "" {
		limitStr = q.Get("page_size")
	}
	if offsetStr == "" && q.Get("page") != "" {
		ps := 20
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 {
			ps = n
		}
		if p, err := strconv.Atoi(q.Get("page")); err == nil && p > 1 {
			offsetStr = strconv.Itoa((p - 1) * ps)
		}
	}

	limit := 20
	offset := 0
	if limitStr != "" {
		if n, err := strconv.Atoi(limitStr); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	if offsetStr != "" {
		if n, err := strconv.Atoi(offsetStr); err == nil && n >= 0 && n <= 100000 {
			offset = n
		}
	}

	searchFilter := &domain.ListUsersFilter{
		Search: query,
		// (#378 R182) the parsed limit/offset were parsed but never applied:
		// the repo always ran LIMIT 20 OFFSET 0 while the handler sliced the
		// 20-row window with corpus-total clamps - page>=2 panicked (slice
		// bounds or nil *User past len) and every other offset silently
		// returned window-1 data. Push the page into the SQL.
		PageSize: limit,
		Offset:   offset,
	}

	if status != "" {
		st := domain.UserStatus(status)
		searchFilter.Status = &st
	}

	if lastLoginBefore := r.URL.Query().Get("last_login_before"); lastLoginBefore != "" {
		// (#667 R57) honest 400 per the #664 family canon (impersonation-audit,
		// audit report): a malformed value silently disabled the dormant-account
		// filter and returned the FULL user list with 200 - the exact drift the
		// family already fixed twice.
		t, err := time.Parse(time.RFC3339, lastLoginBefore)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid last_login_before (RFC3339 required)")
			return
		}
		searchFilter.CreatedBefore = &t
	}

	// Inject tenant context from X-Tenant-ID header so that RLS policies
	// are enforced. Without this, ListUsers → setTenantRLS receives uuid.Nil
	// and the query may bypass tenant isolation.
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	result, err := h.svc.ListUsers(ctx, searchFilter)
	if err != nil {
		// The cause used to be swallowed here: a malformed search predicate
		// (misplaced ESCAPE) answered 500 on every q=... for days with no log
		// line and no request id to correlate.
		slog.Error("user search failed", "error", err, "path", r.URL.Path)
		writeJSONError(w, http.StatusInternalServerError, "failed to search users")
		return
	}

	users := result.Users
	total := result.Total // (#362): corpus total, not the fetched-window length
	if total == 0 {
		total = len(users)
	}
	// (#378 R182) the repo window IS the requested page now (PageSize/
	// Offset flow into the SQL), so no re-slicing by offset - a defensive
	// cap against len(users) can only shorten, never panic.
	end := limit
	if end > len(users) {
		end = len(users)
	}
	page := users[:end]

	userList := make([]map[string]any, 0, len(page))
	for _, u := range page {
		entry := map[string]any{
			"id":         u.ID.String(),
			"username":   u.Username,
			"email":      u.Email,
			"status":     string(u.Status),
			"created_at": u.CreatedAt.Format(time.RFC3339),
		}
		if u.LastLoginAt != nil {
			entry["last_login_at"] = u.LastLoginAt.Format(time.RFC3339)
		} else {
			entry["last_login_at"] = ""
		}
		userList = append(userList, entry)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"users":  userList,
		"count":  len(userList),
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}
