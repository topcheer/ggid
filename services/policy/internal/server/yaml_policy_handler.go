package httpserver

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

type YAMLPolicy struct {
	Name        string        `yaml:"name" json:"name"`
	Description string        `yaml:"description" json:"description"`
	Rules       []YAMLRule    `yaml:"rules" json:"rules"`
	Roles       []string      `yaml:"roles" json:"roles"`
	Bindings    []YAMLBinding `yaml:"bindings" json:"bindings"`
	// (#855 R59) tenant isolation: the store used to be a single global map
	// with no tenant on the record, so the GET dumped every tenant's YAML.
	TenantID string `yaml:"-" json:"-"`
}

type YAMLRule struct {
	Resource  string `yaml:"resource" json:"resource"`
	Action    string `yaml:"action" json:"action"`
	Effect    string `yaml:"effect" json:"effect"`
	Condition string `yaml:"condition,omitempty" json:"condition,omitempty"`
}

type YAMLBinding struct {
	Role     string `yaml:"role" json:"role"`
	Resource string `yaml:"resource" json:"resource"`
}

var (
	yamlPolicyMu sync.RWMutex
	yamlPolicies = make(map[string]*YAMLPolicy)
)

// POST /api/v1/policies/import-yaml — import declarative policy from YAML.
// GET /api/v1/policies/export-yaml — export all policies as YAML.
func (s *HTTPServer) handleYAMLPolicy(w http.ResponseWriter, r *http.Request) {
	// (#855 R59) both directions carry policy definitions - gate them like
	// every sibling mutation/read of policy content. This is a shadow store
	// (no PDP consumer), but the YAML bodies can hold sensitive role/binding
	// config, so cross-tenant writes and dumps are real leaks.
	if !hasAdminScopeAny(r) {
		writeJSONError(w, http.StatusForbidden, "admin privileges required")
		return
	}
	tenantID := r.Header.Get("X-Tenant-ID")
	switch r.Method {
	case http.MethodPost:
		// (#656 R52) the 1MB canon every sibling mutation carries.
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var p YAMLPolicy
		body, rerr := readBody(r)
		if rerr != nil {
			writeJSONError(w, http.StatusBadRequest, "failed to read request body")
			return
		}
		if err := yaml.Unmarshal(body, &p); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid YAML")
			return
		}
		if p.Name == "" {
			p.Name = "policy-" + uuid.New().String()[:8]
		}
		id := uuid.New().String()
		p.TenantID = tenantID
		yamlPolicyMu.Lock()
		yamlPolicies[id] = &p
		yamlPolicyMu.Unlock()
		writeJSON(w, http.StatusCreated, map[string]any{
			"id": id, "name": p.Name, "rules_count": len(p.Rules),
			"roles_count": len(p.Roles), "bindings_count": len(p.Bindings),
			"imported_at": time.Now().UTC().Format(time.RFC3339),
		})
	case http.MethodGet:
		yamlPolicyMu.RLock()
		all := make([]*YAMLPolicy, 0, len(yamlPolicies))
		for _, p := range yamlPolicies {
			// (#855 R59) tenant-scoped export: the old loop had no predicate
			// and dumped every tenant's policies.
			if p.TenantID == tenantID {
				all = append(all, p)
			}
		}
		yamlPolicyMu.RUnlock()
		yamlData, _ := yaml.Marshal(map[string]any{"policies": all})
		w.Header().Set("Content-Type", "application/x-yaml")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, string(yamlData))
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// readBody reads the full request body.
func readBody(r *http.Request) ([]byte, error) {
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 4096)
	for {
		n, err := r.Body.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			// (#656 R52) the old loop broke on ANY read error and returned
			// PARTIAL bytes with nil error - a truncated body could still
			// unmarshal into a half-created policy.
			return buf, err
		}
	}
}
