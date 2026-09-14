package httpserver

import (
	"encoding/json"
	"net/http"
	"sync"
)

type AuditHashChainConfig struct {
	ChainAlgorithm       string   `json:"chain_algorithm"`
	AnchorIntervalBlocks int      `json:"anchor_interval_blocks"`
	CheckpointFrequency  int      `json:"checkpoint_frequency"`
	TamperDetectionMode  string   `json:"tamper_detection_mode"`
	AlertOnTamper        []string `json:"alert_on_tamper"`
	RetentionProofCount  int      `json:"retention_proof_count"`
}

// (#153 R61) The global was swapped without any synchronization while
// handleAuditHashChainConfig and handleHashChainStatus read it - a data
// race on every concurrent admin GET/PUT. All reads and the swap now run
// under this mutex; readers copy under RLock before serializing.
var hashChainConfigMu sync.RWMutex
var globalAuditHashChainConfig = &AuditHashChainConfig{
	ChainAlgorithm:       "sha256",
	AnchorIntervalBlocks: 1000,
	CheckpointFrequency:  100,
	TamperDetectionMode:  "continuous",
	AlertOnTamper:        []string{"webhook", "siem"},
	RetentionProofCount:  10000,
}

// validChainAlgorithms — a tamper-evidence product must never accept a
// broken digest as its chain algorithm (the old handler accepted "md5").
var validChainAlgorithms = map[string]bool{"sha256": true, "sha512": true}

// snapshotHashChainConfig returns a copy of the current config, safe to
// serialize outside the lock.
func snapshotHashChainConfig() AuditHashChainConfig {
	hashChainConfigMu.RLock()
	defer hashChainConfigMu.RUnlock()
	cp := *globalAuditHashChainConfig
	cp.AlertOnTamper = append([]string(nil), globalAuditHashChainConfig.AlertOnTamper...)
	return cp
}

func (s *HTTPServer) handleAuditHashChainConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(snapshotHashChainConfig())
	case http.MethodPut:
		// (#643 R49) this PUT mutates the LIVE audit hash-chain config
		// (anchor interval, algorithm, tamper-alert channels) consumed by
		// chain verification - ungated it let any caller alter tamper
		// detection settings. #635 canon gate.
		if !platformAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		var cfg AuditHashChainConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#153 R61) All numerics bounded (not just anchor), algorithm
		// whitelisted, alert channel list capped.
		if cfg.AnchorIntervalBlocks < 1 || cfg.AnchorIntervalBlocks > 10_000_000 {
			writeJSONError(w, http.StatusBadRequest, "anchor_interval_blocks must be 1..10000000")
			return
		}
		if cfg.CheckpointFrequency < 1 || cfg.CheckpointFrequency > 1_000_000 {
			writeJSONError(w, http.StatusBadRequest, "checkpoint_frequency must be 1..1000000")
			return
		}
		if cfg.RetentionProofCount < 1 || cfg.RetentionProofCount > 10_000_000 {
			writeJSONError(w, http.StatusBadRequest, "retention_proof_count must be 1..10000000")
			return
		}
		if !validChainAlgorithms[cfg.ChainAlgorithm] {
			writeJSONError(w, http.StatusBadRequest, "chain_algorithm must be sha256 or sha512")
			return
		}
		if len(cfg.AlertOnTamper) > 16 {
			writeJSONError(w, http.StatusBadRequest, "too many alert_on_tamper channels")
			return
		}
		for _, ch := range cfg.AlertOnTamper {
			if len(ch) > 32 {
				writeJSONError(w, http.StatusBadRequest, "alert channel name too long")
				return
			}
		}
		if len(cfg.TamperDetectionMode) > 32 {
			writeJSONError(w, http.StatusBadRequest, "tamper_detection_mode too long")
			return
		}
		hashChainConfigMu.Lock()
		globalAuditHashChainConfig = &cfg
		hashChainConfigMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cfg)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
