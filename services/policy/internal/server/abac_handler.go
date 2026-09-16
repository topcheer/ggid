package httpserver

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// abacRegexCache caches compiled regexes for ABAC rule conditions (#547 B1
// R316): the handler used to recompile the pattern per request per regex
// condition. (#803 R39) the original "rule set is admin-bounded" premise was
// WRONG: evaluate takes conditions from the request BODY, so the cache key
// (the regex pattern) is attacker-controllable by any authenticated caller -
// an unbounded sync.Map let each new pattern (~10-100x its size once
// compiled) live forever. Capped now: past the cap, random entries are
// evicted (same approach as the rebac_cache precedent). Invalid patterns are
// NOT cached - the #59 R29 rejection semantics stay live per evaluation.
const abacRegexCacheMax = 1024

var abacRegexCache sync.Map // map[string]*regexp.Regexp

func compileABACRegex(pattern string) (*regexp.Regexp, error) {
	if v, ok := abacRegexCache.Load(pattern); ok {
		return v.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	// (#803 R39) bounded insert: count is cheap relative to Compile; on
	// overflow drop a deterministic pseudo-random victim so a flood of
	// one-shot patterns cannot pin memory. Correctness is unaffected - a
	// cache miss only costs a recompile.
	n := 0
	abacRegexCache.Range(func(_, _ any) bool { n++; return n < abacRegexCacheMax })
	if n >= abacRegexCacheMax {
		abacRegexCache.Range(func(k, _ any) bool {
			abacRegexCache.Delete(k)
			return false // evict exactly one
		})
	}
	abacRegexCache.Store(pattern, re)
	return re, nil
}

// POST /api/v1/policies/abac/evaluate
func (s *HTTPServer) handleABACEvaluate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Attributes map[string]any `json:"attributes"`
		Conditions []struct {
			Field    string `json:"field"`
			Operator string `json:"operator"`
			Value    any    `json:"value"`
		} `json:"conditions"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	type matchedRule struct {
		Field   string `json:"field"`
		Matched bool   `json:"matched"`
		// (#59 R29) InvalidRegex marks a regex condition whose pattern
		// failed to compile - previously such conditions silently evaluated
		// as "no match", indistinguishable from a legitimate non-match.
		InvalidRegex bool `json:"invalid_regex,omitempty"`
	}
	var matched []matchedRule
	allMatched := true

	for _, cond := range req.Conditions {
		actual, exists := req.Attributes[cond.Field]
		matchedResult := false
		invalidRegex := false
		if exists {
			switch cond.Operator {
			case "eq":
				matchedResult = actual == cond.Value
			case "ne":
				matchedResult = actual != cond.Value
			case "in":
				if vals, ok := cond.Value.([]any); ok {
					for _, v := range vals {
						if v == actual {
							matchedResult = true
							break
						}
					}
				}
			case "startsWith":
				if s1, ok := actual.(string); ok {
					if s2, ok := cond.Value.(string); ok {
						matchedResult = strings.HasPrefix(s1, s2)
					}
				}
			case "endsWith":
				if s1, ok := actual.(string); ok {
					if s2, ok := cond.Value.(string); ok {
						matchedResult = strings.HasSuffix(s1, s2)
					}
				}
			case "regex":
				if s1, ok := actual.(string); ok {
					if s2, ok := cond.Value.(string); ok {
						if re, cErr := compileABACRegex(s2); cErr == nil {
							matchedResult = re.MatchString(s1)
						} else {
							// (#59 R29) Surface the invalid pattern instead of a
							// silent no-match; the rule result stays false and
							// allMatched is not polluted further than before.
							invalidRegex = true
						}
					}
				}
			}
		}
		matched = append(matched, matchedRule{Field: cond.Field, Matched: matchedResult, InvalidRegex: invalidRegex})
		if !matchedResult {
			allMatched = false
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"matched":       allMatched,
		"matched_rules": matched,
	})
}
