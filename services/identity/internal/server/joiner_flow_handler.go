package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type PreboardingTask struct {
	TaskID    string `json:"task_id"`
	Title     string `json:"title"`
	Category  string `json:"category"`
	Required  bool   `json:"required"`
	Completed bool   `json:"completed"`
}

type JoinerFlow struct {
	FlowID            string            `json:"flow_id"`
	EmployeeID        string            `json:"employee_id"`
	Name              string            `json:"name"`
	StartDate         string            `json:"start_date"`
	Department        string            `json:"department"`
	RoleTemplates     []string          `json:"role_templates"`
	AutoProvisionApps []string          `json:"auto_provision_apps"`
	PreboardingTasks  []PreboardingTask `json:"preboarding_tasks"`
	Status            string            `json:"status"`
	ProgressPct       float64           `json:"progress_pct"`
	CreatedAt         string            `json:"created_at"`
}

type JoinerFlowRequest struct {
	EmployeeID        string   `json:"employee_id"`
	Name              string   `json:"name"`
	StartDate         string   `json:"start_date"`
	Department        string   `json:"department"`
	RoleTemplates     []string `json:"role_templates"`
	AutoProvisionApps []string `json:"auto_provision_apps"`
}

var (
	joinerFlowsStore sync.Map
)

func init() {
	joinerFlowsStore.Store("seed-1", JoinerFlow{
		FlowID:            "jf-001",
		EmployeeID:        "emp-001",
		Name:              "John Smith",
		StartDate:         "2025-02-01",
		Department:        "Engineering",
		RoleTemplates:     []string{"engineer-base", "github-access"},
		AutoProvisionApps: []string{"slack", "github", "jira", "gsuite"},
		PreboardingTasks: []PreboardingTask{
			{TaskID: "t-1", Title: "Create AD account", Category: "identity", Required: true, Completed: true},
			{TaskID: "t-2", Title: "Provision laptop", Category: "hardware", Required: true, Completed: true},
			{TaskID: "t-3", Title: "Grant repo access", Category: "access", Required: true, Completed: false},
			{TaskID: "t-4", Title: "Schedule orientation", Category: "onboarding", Required: false, Completed: false},
		},
		Status:      "in_progress",
		ProgressPct: 50.0,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	})
}

func (h *HTTPHandler) handleJoinerFlow(w http.ResponseWriter, r *http.Request) {
	// (#796 R36) admin gate: the joiner-flow write surface (role_templates,
	// auto-provision shape) escaped both the gateway admin prefix set and
	// every in-service check - a plain user JWT could POST flows and the GET
	// Range listed the GLOBAL store with no tenant filter. Mirror the
	// journeys sibling (#295 R120): admin scope required for BOTH methods
	// (GET leaks other tenants' flow definitions).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{"error": "admin scope required"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		var flows []JoinerFlow
		joinerFlowsStore.Range(func(_, v any) bool {
			flows = append(flows, v.(JoinerFlow))
			return true
		})
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"flows": flows, "count": len(flows)})
	case http.MethodPost:
		var req JoinerFlowRequest
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.EmployeeID == "" {
			req.EmployeeID = fmt.Sprintf("emp-%d", time.Now().UnixNano()%10000)
		}
		if len(req.RoleTemplates) == 0 {
			req.RoleTemplates = []string{"base-employee"}
		}
		if len(req.AutoProvisionApps) == 0 {
			req.AutoProvisionApps = []string{"email", "slack"}
		}
		// (#552 C8e R318) slice + element caps (webhook-events canon); the
		// 1MB body cap alone allowed tens of thousands of entries.
		if len(req.RoleTemplates) > 32 || len(req.AutoProvisionApps) > 32 {
			writeJSONError(w, http.StatusBadRequest, "too many role templates or apps (max 32 each)")
			return
		}
		for _, t := range req.RoleTemplates {
			if len(t) > 64 {
				writeJSONError(w, http.StatusBadRequest, "role template name too long (max 64 chars)")
				return
			}
		}
		for _, a := range req.AutoProvisionApps {
			if len(a) > 64 {
				writeJSONError(w, http.StatusBadRequest, "app name too long (max 64 chars)")
				return
			}
		}
		// (#552 C8e R318) StartDate used to be a raw client string while
		// CreatedAt in the same record is server-generated RFC3339.
		if _, pErr := time.Parse("2006-01-02", req.StartDate); pErr != nil {
			if _, pErr2 := time.Parse(time.RFC3339, req.StartDate); pErr2 != nil {
				writeJSONError(w, http.StatusBadRequest, "start_date must be YYYY-MM-DD or RFC3339")
				return
			}
		}
		tasks := []PreboardingTask{
			{TaskID: "t-1", Title: "Create identity account", Category: "identity", Required: true, Completed: false},
			{TaskID: "t-2", Title: "Provision hardware", Category: "hardware", Required: true, Completed: false},
			{TaskID: "t-3", Title: "Grant app access", Category: "access", Required: true, Completed: false},
			{TaskID: "t-4", Title: "Schedule orientation", Category: "onboarding", Required: false, Completed: false},
		}
		flow := JoinerFlow{
			FlowID:            fmt.Sprintf("jf-%d", time.Now().UnixNano()%100000),
			EmployeeID:        req.EmployeeID,
			Name:              req.Name,
			StartDate:         req.StartDate,
			Department:        req.Department,
			RoleTemplates:     req.RoleTemplates,
			AutoProvisionApps: req.AutoProvisionApps,
			PreboardingTasks:  tasks,
			Status:            "initiated",
			ProgressPct:       0,
			CreatedAt:         time.Now().UTC().Format(time.RFC3339),
		}
		joinerFlowsStore.Store(flow.FlowID, flow)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(flow)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
