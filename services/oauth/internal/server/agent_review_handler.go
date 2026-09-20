package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

type AgentReview struct {
	ID             string    `json:"id"`
	AgentID        string    `json:"agent_id"`
	Reviewer       string    `json:"reviewer"`
	ScopesReviewed []string  `json:"scopes_reviewed"`
	Decision       string    `json:"decision"`
	Comment        string    `json:"comment"`
	Timestamp      time.Time `json:"timestamp"`
}

// (#615 R40) reviewSeq++ was unsynchronized (concurrent create = ID
// collision + upsert silently overwriting a prior review); the update
// decision window was equally unlocked. One mutex guards both.
var (
	reviewMu  sync.Mutex
	reviewSeq int
)

func handleAgentReviewCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var rv AgentReview
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&rv); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	// (#615 R40) every sibling mutation handler gates; this stack had none.
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	if rv.AgentID == "" || rv.Reviewer == "" {
		writeJSONError(w, r, http.StatusBadRequest, "agent_id and reviewer required")
		return
	}
	if len(rv.Comment) > 2000 {
		writeJSONError(w, r, http.StatusBadRequest, "comment exceeds 2000 chars")
		return
	}
	reviewMu.Lock()
	reviewSeq++
	rv.ID = fmtReviewID(reviewSeq)
	reviewMu.Unlock()
	rv.Timestamp = time.Now()
	if mapRepoVar != nil {
		b, _ := json.Marshal(rv)
		var dataMap map[string]any
		json.Unmarshal(b, &dataMap)
		mapRepoVar.Store(r.Context(), "oauth_agent_reviews", rv.ID, dataMap)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(rv)
}

func handleAgentReviewList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var list []map[string]any
	if mapRepoVar != nil {
		// (#721 R76) bounded scan — the drift/review jobs append without
		// limit, so the whole-table encode grew linearly with table size.
		list, _ = mapRepoVar.List(r.Context(), "oauth_agent_reviews", 500)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(list)
}

func handleAgentReviewGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 5 {
		writeJSONError(w, r, http.StatusBadRequest, "agent id required")
		return
	}
	// (#721) last segment, matching handleAgentReviewUpdate - parts[4] was
	// "reviews" on the /api/v1/agents/reviews/{id} route, so the single-get
	// face always fell through to 404.
	agentID := parts[len(parts)-1]
	if mapRepoVar != nil {
		// (#721 R76) single-row pushdown instead of full-table List +
		// app-side linear scan (ListByKey pushes data->>'agent_id' into
		// SQL, #176 R70 canon).
		rows, _ := mapRepoVar.ListByKey(r.Context(), "oauth_agent_reviews", "agent_id", agentID, 1)
		for _, row := range rows {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(row)
			return
		}
	}
	writeJSONError(w, r, http.StatusNotFound, "review not found")
}

func handleAgentReviewUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) < 5 {
		writeJSONError(w, r, http.StatusBadRequest, "review id required")
		return
	}
	reviewID := parts[len(parts)-1]
	// (#615 R40) gate + enum + decision window lock (was bare mutate).
	if !hasAdminScopeHeader(r) {
		writeJSONError(w, r, http.StatusForbidden, "admin scope required")
		return
	}
	var rv AgentReview
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&rv); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	switch rv.Decision {
	case "approve", "deny", "revoke", "exempt":
	default:
		writeJSONError(w, r, http.StatusBadRequest, "decision must be approve|deny|revoke|exempt")
		return
	}
	if len(rv.Comment) > 2000 {
		writeJSONError(w, r, http.StatusBadRequest, "comment exceeds 2000 chars")
		return
	}
	reviewMu.Lock()
	defer reviewMu.Unlock()
	if mapRepoVar != nil {
		existing, err := mapRepoVar.Get(r.Context(), "oauth_agent_reviews", reviewID)
		if err != nil {
			// (#942 R53) classify per the #225 R89 canon: a genuine miss is a
			// 404, but an infra failure is a 503 - the old code folded both into
			// 404, so a DB outage answered "review not found".
			if !errors.Is(err, errMapNotFound) {
				writeJSONError(w, r, http.StatusServiceUnavailable, "review store unavailable")
				return
			}
			writeJSONError(w, r, http.StatusNotFound, "review not found")
			return
		}
		existing["decision"] = rv.Decision
		existing["comment"] = rv.Comment
		existing["timestamp"] = time.Now()
		if err := mapRepoVar.Store(r.Context(), "oauth_agent_reviews", reviewID, existing); err != nil {
			// (#942 R53) the admin decision was NOT persisted - answering 200
			// here silently lost deny/exempt decisions on DB failures while the
			// review item stayed pending forever. Fail honestly.
			writeJSONError(w, r, http.StatusInternalServerError, "failed to persist review decision")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(existing)
		return
	}
	writeJSONError(w, r, http.StatusNotFound, "review not found")
}

func fmtReviewID(n int) string {
	const hex = "0123456789abcdef"
	if n == 0 {
		return "rev_0"
	}
	var buf []byte
	for n > 0 {
		buf = append([]byte{hex[n%16]}, buf...)
		n /= 16
	}
	return "rev_" + string(buf)
}
