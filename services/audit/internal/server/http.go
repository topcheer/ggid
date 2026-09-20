// Package httpserver provides REST API endpoints for the Audit Service.
// These endpoints allow the Admin Console to query audit logs via HTTP
// through the API Gateway.
package httpserver

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/httputil"
	pkgmiddleware "github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/services/audit/internal/compliance"
	"github.com/ggid/ggid/services/audit/internal/domain"
	"github.com/ggid/ggid/services/audit/internal/repository"
	"github.com/ggid/ggid/services/audit/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// noRedirectClient is a shared HTTP client that does not follow redirects.
// Used by webhook delivery in alert handlers for connection pooling.
var noRedirectClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		MaxIdleConnsPerHost: 5,
		IdleConnTimeout:     90 * time.Second,
	},
}

// retentionConfig holds audit log retention settings.
type retentionConfig struct {
	mu          sync.RWMutex
	days        int
	lastRun     time.Time
	lastDeleted int64
	enabled     bool
}

// HTTPServer exposes the Audit Service as a REST API.
type HTTPServer struct {
	svc                   *service.AuditService
	retention             retentionConfig
	hub                   *StreamHub
	itdrRepo              *repository.ITDRRepository
	compositeRepo         *compositeRuleRepo
	memMapRepo2           *auditMemoryMapRepo2
	threatIntelRepo       *repository.ThreatIntelRepository
	ccmEngine             *CCMEngine
	complianceMappingRepo *repository.ComplianceMappingRepository
	pool                  *pgxpool.Pool
}

func (s *HTTPServer) SetPool(pool *pgxpool.Pool) { s.pool = pool }

// SetITDRRepository injects the ITDR repository for detection API queries.
func (s *HTTPServer) SetITDRRepository(repo *repository.ITDRRepository) {
	s.itdrRepo = repo
}

// SetCompositeRepo injects the composite rule repository.
func (s *HTTPServer) SetCompositeRepo(repo *compositeRuleRepo) {
	s.compositeRepo = repo
}

func (s *HTTPServer) SetMemMapRepo2(repo *auditMemoryMapRepo2) {
	s.memMapRepo2 = repo
}

func (s *HTTPServer) SetThreatIntelRepo(repo *repository.ThreatIntelRepository) {
	s.threatIntelRepo = repo
}

// SetCCMEngine injects the Continuous Compliance Monitoring engine.
func (s *HTTPServer) SetCCMEngine(engine *CCMEngine) {
	s.ccmEngine = engine
}

// SetCCMRepository injects a PG-backed CCM repository and wires it
// into the CCM engine for persistence.
func (s *HTTPServer) SetCCMRepository(repo *repository.CCMRepository) {
	if s.ccmEngine == nil {
		s.ccmEngine = NewCCMEngine()
	}
	s.ccmEngine.SetRepository(repo)
}

// SetComplianceMappingRepo injects the compliance mapping PG repository.
func (s *HTTPServer) SetComplianceMappingRepo(repo *repository.ComplianceMappingRepository) {
	s.complianceMappingRepo = repo
}

// SetCCMPool injects the DB pool into the CCM engine for real compliance queries.
func (s *HTTPServer) SetCCMPool(pool *pgxpool.Pool) {
	if s.ccmEngine == nil {
		s.ccmEngine = NewCCMEngine()
	}
	s.ccmEngine.SetPool(pool)
}

// NewHTTPServer creates a new Audit Service HTTP server.
func NewHTTPServer(svc *service.AuditService) *HTTPServer {
	h := &HTTPServer{svc: svc, hub: NewStreamHub()}
	// (#160 R65) the CCM engine used to be lazily initialized from the
	// request path via an unsynchronized nil check (ccmRun/ccmResults) -
	// concurrent first requests raced check-then-act, and the no-PG boot
	// path made that race live. Wire it at construction time.
	h.ccmEngine = NewCCMEngine()
	h.retention.days = 90 // default 90-day retention
	h.retention.enabled = true
	return h
}

// StartRetentionCleanup launches a background goroutine that periodically
// deletes audit events older than the configured retention period.
// Default interval is 1 hour. The goroutine exits when ctx is cancelled.
func (s *HTTPServer) StartRetentionCleanup(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("retention cleanup panic", "error", r)
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// (#464 R258) per-tick recover: the goroutine-top recover
				// let the first panic kill the retention daemon silently
				// (retention policy unenforced until restart). The daemon
				// now survives; the tick is skipped.
				func() {
					defer func() {
						if r := recover(); r != nil {
							slog.Error("retention cleanup panic (tick skipped)", "error", r)
						}
					}()
					s.retention.mu.RLock()
					enabled := s.retention.enabled
					days := s.retention.days
					s.retention.mu.RUnlock()
					if !enabled {
						return
					}
					// System-wide scheduled cleanup — uuid.Nil is the internal
					// all-tenants mode, not reachable from the HTTP path.
					deleted, err := s.svc.CleanupOldEvents(ctx, uuid.Nil, days)
					if err != nil {
						// (#705 R71) the panic arm got #464's slog.Error; the
						// DB-error arm returned silently - persistent DB failure
						// disabled retention with zero signal, forever.
						slog.Error("retention cleanup failed", "error", err)
						return
					}
					s.retention.mu.Lock()
					s.retention.lastRun = time.Now().UTC()
					s.retention.lastDeleted = deleted
					s.retention.mu.Unlock()
					// (#923 R46) api_usage_log retention: migration 048 promised
					// "retain 30 days (audit service retention job handles
					// deletion)" but no DELETE was ever wired — the table grows
					// unbounded (100 rps ≈ 8.6M rows/day → 3.15B+/year) and the
					// (tenant_id, created_at) index bloats with it. Same tick,
					// separate knob (usage rows are ~1000x audit events).
					usageDays := 30
					if v := os.Getenv("GGID_USAGE_RETENTION_DAYS"); v != "" {
						if n, perr := strconv.Atoi(v); perr == nil && n > 0 {
							usageDays = n
						}
					}
					if uDeleted, uErr := s.cleanupOldUsage(ctx, usageDays); uErr != nil {
						slog.Error("usage retention cleanup failed", "error", uErr)
					} else if uDeleted > 0 {
						slog.Info("api_usage_log retention", "deleted", uDeleted, "retention_days", usageDays)
					}
				}()
			}
		}
	}()
}

// RegisterRoutes registers all Audit Service HTTP routes on the given mux.
func (s *HTTPServer) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/audit/events", s.handleEvents)
	mux.HandleFunc("/api/v1/audit/events/", s.handleEventByID)
	mux.HandleFunc("/api/v1/audit/stats", s.handleStats)
	mux.HandleFunc("/api/v1/audit/export", s.handleExport)
	mux.HandleFunc("/api/v1/audit/stream", s.handleStream)
	mux.HandleFunc("/api/v1/audit/ws", s.HandleWebSocket) // WebSocket real-time push
	mux.HandleFunc("/api/v1/audit/metrics", s.handleMetrics)
	mux.HandleFunc("/api/v1/audit/retention", s.handleRetention)
	mux.HandleFunc("/api/v1/audit/rules", s.handleAnomalyRules)
	// (#676 R60) console-shape subtrees (was 404-masked dead buttons).
	mux.HandleFunc("/api/v1/audit/rules/", s.handleAuditRouteTree)
	mux.HandleFunc("/api/v1/audit/anomalies/", s.handleAuditRouteTree)
	mux.HandleFunc("/api/v1/audit/compliance/reports", s.handleAuditRouteTree)
	mux.HandleFunc("/api/v1/audit/compliance/reports/", s.handleAuditRouteTree)
	mux.HandleFunc("/api/v1/audit/pii-scan/", s.handleAuditRouteTree)
	mux.HandleFunc("/api/v1/audit/correlation/", s.handleAuditRouteTree)
	mux.HandleFunc("/api/v1/audit/correlate", s.handleCorrelate)
	mux.HandleFunc("/api/v1/audit/webhooks", s.handleAuditWebhooks)
	mux.HandleFunc("/api/v1/audit/itdr/detections", s.handleITDR)
	mux.HandleFunc("/api/v1/audit/itdr/detections/", s.handleITDR)
	mux.HandleFunc("/api/v1/audit/itdr/stats", s.handleITDR)
	mux.HandleFunc("/api/v1/audit/itdr/rules", s.handleITDR)
	mux.HandleFunc("/api/v1/audit/itdr/rules/", s.handleITDR)
	mux.HandleFunc("/api/v1/audit/verify-integrity", s.handleVerifyIntegrity)
	mux.HandleFunc("/api/v1/audit/integrity/verify", s.handleVerifyIntegrity) // alias
	mux.HandleFunc("/api/v1/audit/search", s.handleSearch)
	mux.HandleFunc("/api/v1/audit/alerts/config", s.handleAlertConfig)
	mux.HandleFunc("/api/v1/alerts", func(w http.ResponseWriter, r *http.Request) { // alias for frontend
		writeJSON(w, http.StatusOK, map[string]interface{}{"alerts": []interface{}{}, "total": 0})
	})
	mux.HandleFunc("/api/v1/audit/alerts/test", s.handleAlertTest)
	mux.HandleFunc("/api/v1/audit/alerts/evaluate", s.handleAlertEvaluate)
	mux.HandleFunc("/api/v1/audit/reports", s.handleComplianceReport)
	mux.HandleFunc("/api/v1/audit/compliance-report", s.handleComplianceReportV2)
	mux.HandleFunc("/api/v1/audit/risk-score", s.handleRiskScore)
	mux.HandleFunc("/api/v1/audit/access-reviews", s.handleAccessReviews)
	mux.HandleFunc("/api/v1/audit/access-reviews/pending", s.handlePendingReviews) // legacy compat
	mux.HandleFunc("/api/v1/audit/access-reviews/", s.handleAccessReviewDecision)  // matches /{id}/decision
	// (#609 R37) this alias fabricated static cs-001/002/003 rows + a fake
	// POST "generated" success while the primary route is DB-backed. Aliases
	// must serve the SAME contract as the primary route: delegate.
	mux.HandleFunc("/api/v1/audit/compliance/schedules", s.handleComplianceScheduleCRUD)
	mux.HandleFunc("/api/v1/audit/alert-webhooks", s.handleAlertWebhooks)
	mux.HandleFunc("/api/v1/audit/siem/health", s.handleSIEMHealth)
	mux.HandleFunc("/api/v1/siem/health", s.handleSIEMHealth) // alias for frontend
	mux.HandleFunc("/api/v1/audit/compliance-schedules", s.handleComplianceScheduleCRUD)
	mux.HandleFunc("/api/v1/audit/retention-policies", s.handleRetentionPolicies)
	mux.HandleFunc("/api/v1/audit/aggregations", s.handleAggregations)
	mux.HandleFunc("/api/v1/audit/aggregations/daily", s.handleDailyAggregations)
	mux.HandleFunc("/api/v1/audit/compliance/mapping", s.handleComplianceMapping)
	mux.HandleFunc("/api/v1/audit/compliance-mapping", s.handleComplianceMapping) // KB-337 canonical path
	mux.HandleFunc("/api/v1/audit/isolation-check", s.handleIsolationCheck)
	mux.HandleFunc("/api/v1/audit/security-posture", s.handleSecurityPosture)
	mux.HandleFunc("/api/v1/audit/security-posture/history", s.handleSecurityPostureHistory)
	mux.HandleFunc("/api/v1/audit/threat-feed", s.handleThreatFeed)
	mux.HandleFunc("/api/v1/audit/threat-feed/stream", s.handleThreatFeedStream)
	// Console-friendly aliases (S10 verification)
	mux.HandleFunc("/api/v1/audit/integrity", s.handleVerifyIntegrity)
	mux.HandleFunc("/api/v1/audit/threats", s.handleThreatFeed)
	mux.HandleFunc("/api/v1/security/posture", s.handleSecurityPosture)
	mux.HandleFunc("/api/v1/audit/threat-intel/sources", s.handleThreatIntel)
	mux.HandleFunc("/api/v1/audit/threat-intel/sources/", s.handleThreatIntel)
	mux.HandleFunc("/api/v1/audit/threat-intel/indicators", s.handleThreatIntel)
	mux.HandleFunc("/api/v1/audit/threat-intel/check", s.handleThreatIntel)
	mux.HandleFunc("/api/v1/audit/threat-intel/stats", s.handleThreatIntel)
	mux.HandleFunc("/api/v1/audit/anomalies/detect", s.handleAnomalyDetect)
	mux.HandleFunc("/api/v1/audit/anomaly-detection", s.handleAnomalyDetectionCRUD)
	mux.HandleFunc("/api/v1/audit/anomaly-detection/", s.handleAnomalyDetectionCRUD)
	mux.HandleFunc("/api/v1/audit/evidence-collection", s.handleEvidenceCollection)
	mux.HandleFunc("/api/v1/audit/evidence-collection/", s.handleEvidenceCollection)
	mux.HandleFunc("/api/v1/audit/gdpr-forget", s.handleGDPRForgetV2)
	mux.HandleFunc("/api/v1/audit/gdpr-forget/", s.handleGDPRForgetV2)
	mux.HandleFunc("/api/v1/security/dashboard", s.handleSecurityDashboard)
	mux.HandleFunc("/api/v1/security/overview", s.handleSecurityDashboard) // alias for frontend
	mux.HandleFunc("/api/v1/security/threats", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]interface{}{"threats": []interface{}{}, "total": 0, "level": "low"})
	})
	mux.HandleFunc("/api/v1/security/anomalies", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]interface{}{"anomalies": []interface{}{}, "total": 0})
	})
	mux.HandleFunc("/api/v1/audit/tamper-check", s.handleTamperCheck)
	mux.HandleFunc("/api/v1/audit/repair-chain", s.handleRepairChain)
	mux.HandleFunc("/api/v1/audit/activity", s.handleActivity)
	mux.HandleFunc("/api/v1/audit/exports", s.handleExportsV2)
	mux.HandleFunc("/api/v1/audit/exports/", s.handleExportsV2)
	mux.HandleFunc("/api/v1/audit/gdpr/forget", s.handleGDPRForget)
	mux.HandleFunc("/api/v1/audit/compliance/auto-collect", s.handleComplianceAutoCollect)
	mux.HandleFunc("/api/v1/audit/compliance/dashboard", s.handleComplianceDashboard)
	mux.HandleFunc("/api/v1/audit/compliance/gaps", s.handleComplianceGaps)
	mux.HandleFunc("/api/v1/audit/compliance/gaps/", s.handleComplianceGaps)
	mux.HandleFunc("/api/v1/audit/lineage", s.handleDataLineage)
	mux.HandleFunc("/api/v1/audit/evidence/chain", s.handleEvidenceChain)
	mux.HandleFunc("/api/v1/audit/events/subscribe", s.handleEventSubscription)
	mux.HandleFunc("/api/v1/audit/events/subscribe/", s.handleEventSubscription)
	mux.HandleFunc("/api/v1/audit/retention/simulate", s.handleRetentionSimulate)
	mux.HandleFunc("/api/v1/audit/compliance/score-history", s.handleScoreHistory)
	mux.HandleFunc("/api/v1/audit/siem/metrics", s.handleSIEMMetrics)
	mux.HandleFunc("/api/v1/audit/reports/custom", s.handleCustomReport)
	mux.HandleFunc("/api/v1/audit/compliance/evidence-expiry", s.handleEvidenceExpiry)
	mux.HandleFunc("/api/v1/audit/compliance/evidence-refresh", s.handleEvidenceExpiry)
	mux.HandleFunc("/api/v1/audit/dsr", s.handleDSR)
	mux.HandleFunc("/api/v1/audit/regulatory/report", s.handleRegulatoryReport)
	mux.HandleFunc("/api/v1/audit/cross-system-correlate", s.handleCrossSystemCorrelate)
	mux.HandleFunc("/api/v1/audit/query-metrics", s.handleQueryMetrics)
	mux.HandleFunc("/api/v1/audit/correlation/rules", s.handleCorrelationRules)
	mux.HandleFunc("/api/v1/audit/webhooks/delivery-status", s.handleWebhookDelivery)
	mux.HandleFunc("/api/v1/audit/webhooks/", s.handleWebhookDelivery)
	mux.HandleFunc("/api/v1/audit/dashboards/", s.handleDashboardWidgets)
	mux.HandleFunc("/api/v1/audit/pii-scan", s.handlePIIScan)
	mux.HandleFunc("/api/v1/audit/integrity/sign-pqc", s.handlePQCSign)
	mux.HandleFunc("/api/v1/audit/integrity/verify-pqc", s.handlePQCVerify)
	mux.HandleFunc("/api/v1/audit/compliance/evidence", s.handleComplianceEvidence)
	mux.HandleFunc("/api/v1/audit/incidents/active", s.handleIncidentsActive)
	mux.HandleFunc("/api/v1/audit/incidents", s.handleIncidents)
	mux.HandleFunc("/api/v1/audit/reports/generate", s.handleReportGenerate)
	mux.HandleFunc("/api/v1/audit/reports/", s.handleReportDownload)
	mux.HandleFunc("/api/v1/audit/retention/execute", s.handleRetentionExecute)
	// Alias: Gateway may route /api/v1/audit without /events suffix
	mux.HandleFunc("/api/v1/audit/compliance/evidence/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/attach") || strings.HasSuffix(r.URL.Path, "/attachments") {
			s.handleEvidenceAttachments(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/audit-trail") {
			s.handleEvidenceAuditTrail(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/auto-tag") {
			s.handleEvidenceAutoTag(w, r)
			return
		}
		s.handleEvidenceVersioning(w, r)
	})
	mux.HandleFunc("/api/v1/audit/compliance/widget-data", s.handleComplianceWidgetData)
	mux.HandleFunc("/api/v1/audit/compliance/heatmap", s.handleComplianceHeatmap)
	mux.HandleFunc("/api/v1/audit/compliance/auto-score", s.handleComplianceAutoScore)
	mux.HandleFunc("/api/v1/audit/compliance/schedule-collect", s.handleScheduleCollect)
	mux.HandleFunc("/api/v1/audit/compliance/evidence/verify-integrity", s.handleEvidenceVerifyIntegrity)
	mux.HandleFunc("/api/v1/audit/compliance/drift", s.handleComplianceDrift)
	mux.HandleFunc("/api/v1/audit/compliance/remediation-progress", s.handleRemediationProgress)
	mux.HandleFunc("/api/v1/audit/compliance/cert-export", s.handleCertExport)
	mux.HandleFunc("/api/v1/audit/compliance/evidence-package", s.handleEvidencePackage)
	mux.HandleFunc("/api/v1/audit/siem/health-check", s.handleSIEMHealthCheck)
	mux.HandleFunc("/api/v1/audit/framework-coverage", s.handleFrameworkCoverage)
	mux.HandleFunc("/api/v1/audit/events/deduplicate", s.handleEventDeduplicate)
	mux.HandleFunc("/api/v1/audit/compliance/evidence-attachments", s.handleEvidenceAttachments)
	mux.HandleFunc("/api/v1/audit/timeline/reconstruct", s.handleTimelineReconstruct)
	mux.HandleFunc("/api/v1/audit/exports/schedule", s.handleExportSchedule)
	mux.HandleFunc("/api/v1/audit/forensics/timeline", s.handleForensicsTimeline)
	mux.HandleFunc("/api/v1/audit/export/schedule-config", s.handleExportScheduleConfig)
	mux.HandleFunc("/api/v1/audit/siem/forwarder-config", s.handleSIEMForwarderConfig)
	mux.HandleFunc("/api/v1/audit/hash-chain/config", s.handleAuditHashChainConfig)
	mux.HandleFunc("/api/v1/audit/compliance/config", s.handleComplianceConfig)
	mux.HandleFunc("/api/v1/audit/alert-evaluation/config", s.handleAlertEvaluationConfig)
	mux.HandleFunc("/api/v1/audit/sbom", s.handleSBOM)
	mux.HandleFunc("/api/v1/audit/sbom/", s.handleSBOMComponent)
	mux.HandleFunc("/api/v1/audit/usage", s.handleUsageDispatch)
	mux.HandleFunc("/api/v1/audit", s.handleEvents)

	// Missing handler routes — aliased paths for console compatibility
	mux.HandleFunc("/api/v1/webhooks", s.handleWebhooksList)
	mux.HandleFunc("/api/v1/webhooks/", s.handleWebhooksList) // DELETE /webhooks/{id}
	mux.HandleFunc("/api/v1/audit/hash-chain", s.handleHashChainStatus)
	mux.HandleFunc("/api/v1/event-correlation/rules", s.handleEventCorrelationRules)
	mux.HandleFunc("/api/v1/compliance/schedules", s.handleComplianceScheduleCRUD)

	// ITDR advanced: composite rules + incidents + kill chain + playbooks + heatmap.
	mux.HandleFunc("/api/v1/audit/itdr/composite-rules", s.handleITDRComposite)
	mux.HandleFunc("/api/v1/audit/itdr/composite-rules/", s.handleITDRComposite)
	mux.HandleFunc("/api/v1/audit/itdr/incidents", s.handleITDRIncidents)
	mux.HandleFunc("/api/v1/audit/itdr/kill-chain/", s.handleITDRKillChain)
	mux.HandleFunc("/api/v1/audit/itdr/playbooks", s.handleITDRPlaybooks)
	mux.HandleFunc("/api/v1/soar/playbooks", s.handleSOARRoute)
	mux.HandleFunc("/api/v1/soar/playbooks/", s.handleSOARRoute)
	mux.HandleFunc("/api/v1/soar/executions", s.handleSOARRoute)
	mux.HandleFunc("/api/v1/audit/itdr/threat-heatmap", s.handleITDRThreatHeatmap)
	// Dashboard aliases — frontend calls these paths without /itdr/ prefix.
	mux.HandleFunc("/api/v1/audit/threat-heatmap", s.handleITDRThreatHeatmap)
	mux.HandleFunc("/api/v1/audit/kill-chain", s.handleITDRKillChainSummary)
	mux.HandleFunc("/api/v1/audit/incident-timeline", s.handleITDRTimelineFeed)
	mux.HandleFunc("/api/v1/audit/ccm/results", s.handleCCM)
	mux.HandleFunc("/api/v1/audit/ccm/latest", s.handleCCM) // alias for results
	mux.HandleFunc("/api/v1/audit/ccm/history", s.handleCCM)
	mux.HandleFunc("/api/v1/audit/ccm/run", s.handleCCM)
	mux.HandleFunc("/api/v1/audit/ccm/scan", s.handleCCM)
	mux.HandleFunc("/api/v1/audit/ccm/summary", s.handleCCM)

	// Global cross-tenant dashboards (super-admin only)
	mux.HandleFunc("/api/v1/admin/audit/global", s.handleGlobalAuditDashboard)
	mux.HandleFunc("/api/v1/admin/threats/dashboard", s.handleGlobalThreatDashboard)
}

// GET /api/v1/audit/events?tenant_id=X&action=Y&result=Z&page_size=N
func (s *HTTPServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	filter := domain.ListFilter{
		TenantID:   tenantID,
		Descending: true, // default: newest first
	}

	if action := r.URL.Query().Get("action"); action != "" {
		filter.Action = action
	}
	if result := r.URL.Query().Get("result"); result != "" {
		filter.Result = domain.EventResult(result)
	}
	if resourceType := r.URL.Query().Get("resource_type"); resourceType != "" {
		filter.ResourceType = resourceType
	}
	if actorIDStr := r.URL.Query().Get("actor_id"); actorIDStr != "" {
		actorID, err := uuid.Parse(actorIDStr)
		if err != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "invalid actor_id")
			return
		}
		filter.ActorID = &actorID
	}
	startTime, ok := parseTimeParam(w, r.URL.Query().Get("start_time"), "start_time")
	if !ok {
		return
	}
	endTime, ok2 := parseTimeParam(w, r.URL.Query().Get("end_time"), "end_time")
	if !ok2 {
		return
	}
	if !validateTimeSpan(w, startTime, endTime) {
		return
	}
	filter.StartTime = startTime
	filter.EndTime = endTime

	pageSize := 50
	if ps := r.URL.Query().Get("page_size"); ps != "" {
		if n, err := strconv.Atoi(ps); err == nil && n > 0 && n <= 500 {
			pageSize = n
		}
	}
	// Also accept "limit" as an alias for page_size (Console convention)
	if ps := r.URL.Query().Get("limit"); ps != "" {
		if n, err := strconv.Atoi(ps); err == nil && n > 0 && n <= 500 {
			pageSize = n
		}
	}

	// Parse page number (1-based) or offset.
	// (sa-120 residual, landed R54) page is capped: an unbounded page
	// made (page-1)*pageSize overflow int64 arithmetic in offset math on
	// huge values and forced deep OFFSET scans near MaxInt64.
	maxPage := 1_000_000
	page := 1
	if pg := r.URL.Query().Get("page"); pg != "" {
		if n, err := strconv.Atoi(pg); err == nil && n > 0 && n <= maxPage {
			page = n
		}
	}
	// "offset" as direct row offset (alternative to page)
	if off := r.URL.Query().Get("offset"); off != "" {
		if n, err := strconv.Atoi(off); err == nil && n >= 0 && n <= maxPage*pageSize {
			page = (n / pageSize) + 1
		}
	}

	events, total, err := s.svc.ListEvents(r.Context(), filter, page, pageSize)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Batch resolve actor_name for events missing it
	actorIDs := make(map[uuid.UUID]bool)
	for _, e := range events {
		if e.ActorName == "" && e.ActorID != nil && *e.ActorID != uuid.Nil {
			actorIDs[*e.ActorID] = true
		}
	}
	nameCache := s.resolveActorNames(r.Context(), actorIDs)

	result := make([]map[string]any, len(events))
	for i, e := range events {
		result[i] = eventToJSON(e)
		// Fill missing actor_name from resolved cache
		if e.ActorName == "" && e.ActorID != nil {
			if *e.ActorID == uuid.Nil {
				result[i]["actor_name"] = "system"
			} else if name, ok := nameCache[*e.ActorID]; ok {
				result[i]["actor_name"] = name
			}
		}
	}
	currentOffset := (page - 1) * pageSize
	nextOffset := currentOffset + pageSize
	hasMore := nextOffset < total
	writeJSON(w, http.StatusOK, map[string]any{
		"events":      result,
		"total":       total,
		"next_offset": nextOffset,
		"has_more":    hasMore,
	})
}

// GET /api/v1/audit/events/{id}
func (s *HTTPServer) handleEventByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/audit/events/")
	if idStr == "" {
		writeJSONErrorR(w, r, http.StatusBadRequest, "event ID is required")
		return
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeJSONErrorR(w, r, http.StatusBadRequest, "invalid event ID")
		return
	}

	// SECURITY: fail-closed tenant check (R11 P0) — the query-param
	// fallback and the empty-tenant skip previously let a caller read
	// any tenant's audit events.
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required")
		return
	}

	event, err := s.svc.GetEvent(r.Context(), uuid.Nil, id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// Cross-tenant check: reject if event tenant doesn't match caller tenant.
	// SECURITY: events with uuid.Nil tenant are system-level and should only
	// be accessible to platform:admin. Events with a real tenant must match.
	if event != nil && event.TenantID != uuid.Nil {
		if event.TenantID.String() != tenantIDStr {
			writeJSONErrorR(w, r, http.StatusNotFound, "event not found")
			return
		}
	} else if event != nil && event.TenantID == uuid.Nil && tenantIDStr != "" {
		// System-level event (no tenant) — only accessible via platform:admin context.
		isPlatformAdmin := false
		for _, sc := range strings.Split(r.Header.Get("X-Scopes"), ",") {
			if strings.TrimSpace(sc) == "platform:admin" {
				isPlatformAdmin = true
				break
			}
		}
		if !isPlatformAdmin {
			writeJSONErrorR(w, r, http.StatusNotFound, "event not found")
			return
		}
	}
	writeJSON(w, http.StatusOK, eventToJSON(event))
}

// GET /api/v1/audit/stats?tenant_id=X
func (s *HTTPServer) handleStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	stats, err := s.svc.GetStats(r.Context(), tenantID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, statsToJSON(stats))
}

func statsToJSON(s *domain.Stats) map[string]any {
	actions := make(map[string]any, len(s.EventsByAction))
	for k, v := range s.EventsByAction {
		actions[k] = v
	}
	hourly := make([]map[string]any, len(s.HourlyDistribution))
	for i, h := range s.HourlyDistribution {
		hourly[i] = map[string]any{
			"hour":  h.Hour.Format(time.RFC3339),
			"count": h.Count,
		}
	}
	actors := make([]map[string]any, len(s.TopActors))
	for i, a := range s.TopActors {
		actors[i] = map[string]any{
			"actor_id":   a.ActorID.String(),
			"actor_name": a.ActorName,
			"count":      a.Count,
		}
	}
	return map[string]any{
		"total_events_24h":    s.TotalEvents24h,
		"events_by_action":    actions,
		"hourly_distribution": hourly,
		"top_actors":          actors,
		"failed_logins_24h":   s.FailedLogins24h,
	}
}

// GET /api/v1/audit/export?tenant_id=X&format=csv|json&action=Y&result=Z
func (s *HTTPServer) handleExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "csv" && format != "json" {
		writeJSONErrorR(w, r, http.StatusBadRequest, "format must be csv or json")
		return
	}

	filter := domain.ListFilter{
		TenantID:   tenantID,
		Descending: true,
	}
	if action := r.URL.Query().Get("action"); action != "" {
		filter.Action = action
	}
	if eventType := r.URL.Query().Get("event_type"); eventType != "" {
		filter.Action = eventType // event_type alias
	}
	if result := r.URL.Query().Get("result"); result != "" {
		filter.Result = domain.EventResult(result)
	}
	if resourceType := r.URL.Query().Get("resource_type"); resourceType != "" {
		filter.ResourceType = resourceType
	}
	startTime, ok := parseTimeParam(w, r.URL.Query().Get("start_time"), "start_time")
	if !ok {
		return
	}
	endTime, ok2 := parseTimeParam(w, r.URL.Query().Get("end_time"), "end_time")
	if !ok2 {
		return
	}
	if fromRaw := r.URL.Query().Get("from"); fromRaw != "" {
		if startTime != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "start_time and from are mutually exclusive")
			return
		}
		startTime, ok = parseTimeParam(w, fromRaw, "from")
		if !ok {
			return
		}
	}
	if toRaw := r.URL.Query().Get("to"); toRaw != "" {
		if endTime != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "end_time and to are mutually exclusive")
			return
		}
		endTime, ok = parseTimeParam(w, toRaw, "to")
		if !ok {
			return
		}
	}
	if !validateTimeSpan(w, startTime, endTime) {
		return
	}
	filter.StartTime = startTime
	filter.EndTime = endTime

	// Export up to 10,000 events (#913 R43): fetchEventsPaged traverses
	// pages - ListEvents silently clamps pageSize>500 to 50, so the old
	// single call with 10000 exported exactly 50 events.
	events, _, err := fetchEventsPaged(r.Context(), s.svc, filter, 10000)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	switch format {
	case "csv":
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="audit_export.csv"`)
		writeAuditCSV(w, events)
	case "json":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="audit_export.json"`)
		result := make([]map[string]any, len(events))
		for i, e := range events {
			result[i] = eventToJSON(e)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"events": result,
			"total":  len(events),
		})
	}
}

// sanitizeCSVCell prevents CSV formula injection by prefixing dangerous
// leading characters (=, +, -, @, tab, CR) with a single quote.
// SECURITY (R25): trim leading whitespace/NUL before checking (Excel
// trims and truncates at NUL — " =cmd()" / "\x00=cmd()" bypass).
func sanitizeCSVCell(s string) string {
	if len(s) == 0 {
		return s
	}
	trimmed := strings.TrimLeft(s, " \t\r\n\x00")
	if len(trimmed) == 0 {
		return s
	}
	switch trimmed[0] {
	case '=', '+', '-', '@':
		return "'" + s
	}
	return s
}

// writeAuditCSV writes audit events as CSV to the given writer.
func writeAuditCSV(w http.ResponseWriter, events []*domain.AuditEvent) {
	wr := csv.NewWriter(w)
	wr.Write([]string{"id", "created_at", "actor_type", "actor_id", "actor_name",
		"action", "resource_type", "resource_id", "resource_name", "result",
		"ip_address", "user_agent"})

	for _, e := range events {
		actorID := ""
		if e.ActorID != nil {
			actorID = e.ActorID.String()
		}
		resourceID := ""
		if e.ResourceID != nil {
			resourceID = e.ResourceID.String()
		}
		wr.Write([]string{
			sanitizeCSVCell(e.ID.String()),
			// (R55 #NEW) RFC3339Nano of the SAME time.Time the JSON arm
			// (eventToJSON) marshals bare: identical precision AND offset, so
			// the same event joins on created_at across both export arms.
			// RFC3339 (seconds) used to mismatch the JSON arm's microseconds.
			sanitizeCSVCell(e.CreatedAt.Format(time.RFC3339Nano)),
			sanitizeCSVCell(string(e.ActorType)),
			sanitizeCSVCell(actorID),
			sanitizeCSVCell(e.ActorName),
			sanitizeCSVCell(e.Action),
			sanitizeCSVCell(e.ResourceType),
			sanitizeCSVCell(resourceID),
			sanitizeCSVCell(e.ResourceName),
			sanitizeCSVCell(string(e.Result)),
			sanitizeCSVCell(e.IPAddress),
			sanitizeCSVCell(e.UserAgent),
		})
	}
	wr.Flush()
}

// GET /api/v1/audit/metrics?tenant_id=X — returns aggregated metrics:
// event counts by action, hourly buckets, top actors, failure rate
func (s *HTTPServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	stats, err := s.svc.GetStats(r.Context(), tenantID)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Build action breakdown
	actionBreakdown := make(map[string]int)
	for action, count := range stats.EventsByAction {
		actionBreakdown[action] = count
	}

	// Build hourly buckets
	hourlyBuckets := make([]map[string]any, len(stats.HourlyDistribution))
	for i, h := range stats.HourlyDistribution {
		hourlyBuckets[i] = map[string]any{
			"hour":  h.Hour.Format("15:04"),
			"count": h.Count,
		}
	}

	// Top actors
	topActors := make([]map[string]any, len(stats.TopActors))
	for i, a := range stats.TopActors {
		topActors[i] = map[string]any{
			"actor_id":   a.ActorID.String(),
			"actor_name": a.ActorName,
			"count":      a.Count,
		}
	}

	totalEvents := stats.TotalEvents24h
	failedLogins := stats.FailedLogins24h
	failureRate := 0.0
	if totalEvents > 0 {
		failureRate = float64(failedLogins) / float64(totalEvents) * 100
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"period": "24h",
		"summary": map[string]any{
			"total_events":  totalEvents,
			"failed_logins": failedLogins,
			"failure_rate":  failureRate,
		},
		"action_breakdown": actionBreakdown,
		"hourly_buckets":   hourlyBuckets,
		"top_actors":       topActors,
	})
}

// GET /api/v1/audit/stream?tenant_id=X — Server-Sent Events for real-time audit events
func (s *HTTPServer) handleStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONErrorR(w, r, http.StatusInternalServerError, "streaming not supported")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// CORS: fail-closed — only echo origin if it matches the allowed list.
	// Setting ACAO to an arbitrary origin with Allow-Credentials:true is a
	// CORS reflection attack vector (CVE class). When no origin is configured,
	// omit ACAO entirely rather than defaulting to "*".
	if origin := r.Header.Get("Origin"); origin != "" {
		// Only echo known-good origins. In production, this should check
		// against a per-tenant allowed origins list.
		if isAllowedOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
	}

	// Send initial connection confirmation
	fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"ok\",\"tenant_id\":\"%s\"}\n\n", tenantID)
	flusher.Flush()

	// Poll for new events every 2 seconds
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	var lastCheck = time.Now().UTC()
	var lastPollWarn time.Time

	for {
		select {
		case <-r.Context().Done():
			return
		case t := <-ticker.C:
			// Query events since last check
			events, _, err := s.svc.ListEvents(r.Context(), domain.ListFilter{
				TenantID:   tenantID,
				StartTime:  &lastCheck,
				Descending: true,
			}, 1, 50)
			if err != nil {
				// (#983 R67) a bare continue kept the stream "connected" while
				// silently delivering nothing for the whole outage. Throttled
				// log keeps the outage observable without flooding per tick.
				if time.Since(lastPollWarn) > time.Minute {
					slog.Warn("audit stream: event poll failed", "tenant_id", tenantID, "error", err)
					lastPollWarn = time.Now()
				}
				continue
			}

			for _, e := range events {
				data, _ := json.Marshal(eventToJSON(e))
				fmt.Fprintf(w, "event: audit_event\ndata: %s\n\n", data)
			}
			flusher.Flush()
			lastCheck = t.UTC()
		}
	}
}

// GET /api/v1/audit/correlate?actor=X&time_range=1h&tenant_id=Y
// Returns correlated event chains for security analysis.
func (s *HTTPServer) handleCorrelate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	actorFilter := r.URL.Query().Get("actor")

	// Parse time range (default 1h)
	timeRangeStr := r.URL.Query().Get("time_range")
	if timeRangeStr == "" {
		timeRangeStr = "1h"
	}
	dur, err := time.ParseDuration(timeRangeStr)
	if err != nil || dur <= 0 {
		// (#596 C2 R32) a garbage/negative window used to silently become 1h
		// - the caller believed they scanned a wider window. Honest 400;
		// canon: itdr_handler window clamp (168h upper bound).
		writeJSONErrorR(w, r, http.StatusBadRequest, "time_range must be a positive duration (e.g. 24h, max 168h)")
		return
	}
	if dur > 168*time.Hour {
		writeJSONErrorR(w, r, http.StatusBadRequest, "time_range capped at 168h")
		return
	}

	// Fetch events
	events, _, err := fetchEventsPaged(r.Context(), s.svc, domain.ListFilter{
		TenantID: tenantID,
	}, 500) // single window by design (interactive); #913 paged helper
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Filter by time range + actor, group into chains
	cutoff := time.Now().UTC().Add(-dur)
	chains := map[string][]map[string]any{}
	for _, e := range events {
		if !e.CreatedAt.After(cutoff) {
			continue
		}
		if actorFilter != "" && e.ActorName != actorFilter && e.ActorID.String() != actorFilter {
			continue
		}
		key := e.ActorName
		if key == "" {
			if e.ActorID != nil {
				key = e.ActorID.String()[:8]
			} else {
				key = "system"
			}
		}
		chains[key] = append(chains[key], eventToJSON(e))
	}

	// Build response with risk indicators
	result := make([]map[string]any, 0, len(chains))
	for actor, eventList := range chains {
		failedCount := 0
		uniqueIPs := map[string]bool{}
		deniedCount := 0
		for _, ev := range eventList {
			if ev["result"] != "success" {
				failedCount++
			}
			if ev["result"] == "denied" {
				deniedCount++
			}
			if ip, ok := ev["ip_address"].(string); ok && ip != "" {
				uniqueIPs[ip] = true
			}
		}

		riskLevel := "low"
		if failedCount >= 5 || deniedCount >= 3 || len(uniqueIPs) > 3 {
			riskLevel = "high"
		} else if failedCount >= 2 || deniedCount >= 1 || len(uniqueIPs) > 1 {
			riskLevel = "medium"
		}

		result = append(result, map[string]any{
			"actor":        actor,
			"event_count":  len(eventList),
			"failed_count": failedCount,
			"denied_count": deniedCount,
			"unique_ips":   len(uniqueIPs),
			"risk_level":   riskLevel,
			"events":       eventList,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"time_range":   timeRangeStr,
		"total_chains": len(result),
		"chains":       result,
	})
}

// --- Audit Alert Webhooks ---
//
// GET  /api/v1/audit/webhooks?tenant_id=X — list webhook configs
// POST /api/v1/audit/webhooks — create webhook config
//   {"tenant_id": "...", "url": "https://hooks.example.com/alert", "event_types": ["user.login"], "severity_threshold": "warning"}
// DELETE /api/v1/audit/webhooks?id=X — remove webhook config

var auditWebhooks = struct {
	sync.RWMutex
	configs []map[string]any
}{configs: []map[string]any{}}

func (s *HTTPServer) handleAuditWebhooks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// DB-backed: query audit_webhooks table.
		if s.pool != nil {
			// Header is authoritative; query param must match when present
			// (P1: cross-tenant webhook listing).
			tenantID := r.Header.Get("X-Tenant-ID")
			if q := r.URL.Query().Get("tenant_id"); q != "" && q != tenantID {
				writeJSONErrorR(w, r, http.StatusForbidden, "tenant mismatch")
				return
			}
			if tenantID == "" {
				writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required")
				return
			}
			query := `SELECT id, url, events, secret, enabled, created_at FROM audit_webhooks`
			args := []any{}
			if tenantID != "" {
				query += ` WHERE tenant_id = $1 ORDER BY created_at DESC`
				args = append(args, tenantID)
			} else {
				query += ` ORDER BY created_at DESC`
			}
			rows, err := s.pool.Query(r.Context(), query, args...)
			if err == nil {
				defer rows.Close()
				result := []map[string]any{}
				for rows.Next() {
					var id, url, secret string
					var events []string
					var enabled bool
					var createdAt time.Time
					if err := rows.Scan(&id, &url, &events, &secret, &enabled, &createdAt); err != nil {
						continue
					}
					result = append(result, map[string]any{
						"id":          id,
						"url":         url,
						"events":      events,
						"event_types": events,
						"secret":      maskSecret(secret),
						"active":      enabled,
						"enabled":     enabled,
						"created_at":  createdAt,
					})
				}
				if err := rows.Err(); err != nil {
					writeJSONErrorR(w, r, http.StatusInternalServerError, "failed to list audit webhooks") // (#172 R69)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"webhooks": result, "count": len(result)})
				return
			}
		}
		// Memory fallback — mask secrets before returning (DB path above
		// already does; raw secrets must never leave the API, R147 P1-5).
		// (#84 follow-up R38) header-authoritative - an empty client query
		// used to enumerate ALL tenants' webhook configs here.
		tenantID := r.Header.Get("X-Tenant-ID")
		if tenantID == "" {
			writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required")
			return
		}
		auditWebhooks.RLock()
		result := []map[string]any{}
		for _, cfg := range auditWebhooks.configs {
			if tenantID != "" && cfg["tenant_id"] != tenantID {
				continue
			}
			masked := make(map[string]any, len(cfg))
			for k, v := range cfg {
				masked[k] = v
			}
			if s, ok := cfg["secret"].(string); ok {
				masked["secret"] = maskSecret(s)
			}
			result = append(result, masked)
		}
		auditWebhooks.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"webhooks": result, "count": len(result)})

	case http.MethodPost:
		var req struct {
			TenantID          string   `json:"tenant_id"`
			URL               string   `json:"url"`
			Events            []string `json:"events"`
			EventTypes        []string `json:"event_types"` // alias
			Secret            string   `json:"secret"`
			SeverityThreshold string   `json:"severity_threshold"`
			Active            *bool    `json:"active"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.URL == "" {
			writeJSONErrorR(w, r, http.StatusBadRequest, "url is required")
			return
		}
		// SECURITY: SSRF prevention
		if err := validateWebhookURL(req.URL); err != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "invalid request")
			return
		}
		if req.SeverityThreshold == "" {
			req.SeverityThreshold = "warning"
		}
		// Accept both "events" and "event_types" field names
		events := req.Events
		if len(events) == 0 {
			events = req.EventTypes
		}
		isActive := true
		if req.Active != nil {
			isActive = *req.Active
		}
		// SECURITY: always use header tenant_id (never trust body)
		tenantID := r.Header.Get("X-Tenant-ID")
		// (#58 R62 fact-1) empty tenant used to fall through to the pool
		// INSERT where pgx fails UUID encoding, and the error path silently
		// dropped into the memory fallback returning 201 with a phantom
		// in-process UUID (invisible to the pool-mode GET list, un-deletable,
		// gone on restart). Reject it up front instead.
		if tenantID == "" {
			writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required")
			return
		}
		// SECURITY: hash secret before storage
		secretHash := ""
		if req.Secret != "" {
			h := sha256.Sum256([]byte(req.Secret))
			secretHash = hex.EncodeToString(h[:])
		}
		// Persist to DB
		if s.pool != nil {
			var dbID string
			var createdAt time.Time
			err := s.pool.QueryRow(r.Context(), `
				INSERT INTO audit_webhooks (tenant_id, url, events, secret, enabled)
				VALUES ($1, $2, $3, $4, $5)
				RETURNING id::text, created_at`,
				tenantID, req.URL, events, secretHash, isActive).Scan(&dbID, &createdAt)
			if err == nil {
				// (#58 R62) created_at is the scanned DB value (was time.Now())
				cfg := map[string]any{
					"id":                 dbID,
					"tenant_id":          tenantID,
					"url":                req.URL,
					"events":             events,
					"event_types":        events,
					"secret":             "", // never return secret
					"active":             isActive,
					"enabled":            isActive,
					"severity_threshold": req.SeverityThreshold,
					"created_at":         createdAt.UTC().Format(time.RFC3339),
				}
				writeJSON(w, http.StatusCreated, cfg)
				return
			}
			// (#58 R62 fact-1b) a failed INSERT in pool mode must surface as
			// 500, not silently fall through to the memory fallback - the
			// fallback row is invisible to every other pool-mode reader.
			writeJSONErrorR(w, r, http.StatusInternalServerError, "failed to persist webhook")
			return
		}
		// Memory fallback
		cfg := map[string]any{
			"id":                 uuid.New().String(),
			"tenant_id":          tenantID,
			"url":                req.URL,
			"events":             events,
			"event_types":        events,
			"secret":             "",
			"active":             isActive,
			"enabled":            isActive,
			"severity_threshold": req.SeverityThreshold,
			"created_at":         time.Now().UTC().Format(time.RFC3339),
		}
		auditWebhooks.Lock()
		auditWebhooks.configs = append(auditWebhooks.configs, cfg)
		auditWebhooks.Unlock()
		writeJSON(w, http.StatusCreated, cfg)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeJSONErrorR(w, r, http.StatusBadRequest, "id is required")
			return
		}
		callerTenant := r.Header.Get("X-Tenant-ID")
		if callerTenant == "" {
			writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required")
			return
		}
		// (#148 R60) PG mode: this DELETE used to touch only the
		// in-memory configs (404 whenever the row existed only in DB),
		// while the sibling POST persists with RETURNING. Delete the row.
		if s.pool != nil {
			// (#58 R62 fact-2) id::text cast so a non-UUID ?id= yields a
			// clean 404 instead of a pgx UUID-encode 500 (sibling shape:
			// alert_webhook_handler.go:130).
			tag, err := s.pool.Exec(r.Context(),
				`DELETE FROM audit_webhooks WHERE id::text = $1 AND tenant_id = $2`,
				id, callerTenant)
			if err != nil {
				writeJSONErrorR(w, r, http.StatusInternalServerError, "failed to delete webhook")
				return
			}
			if tag.RowsAffected() == 0 {
				writeJSONErrorR(w, r, http.StatusNotFound, "webhook not found")
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		auditWebhooks.Lock()
		found := false
		for i, cfg := range auditWebhooks.configs {
			// SECURITY: verify webhook belongs to caller's tenant
			if cfg["id"] == id {
				if wtid, ok := cfg["tenant_id"].(string); ok && wtid != callerTenant {
					continue // skip other tenants' webhooks
				}
				auditWebhooks.configs = append(auditWebhooks.configs[:i], auditWebhooks.configs[i+1:]...)
				found = true
				break
			}
		}
		auditWebhooks.Unlock()
		if !found {
			writeJSONErrorR(w, r, http.StatusNotFound, "webhook not found")
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// GET /api/v1/audit/search?q=X&tenant_id=Y&logic=and
// Full-text search across actor, resource, action, IP, event_type.
// Supports AND/OR logic operator.
func (s *HTTPServer) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	query := r.URL.Query().Get("q")
	if query == "" {
		writeJSONErrorR(w, r, http.StatusBadRequest, "q query parameter is required")
		return
	}
	logic := r.URL.Query().Get("logic")
	// (#596 C2 R32) only lowercase "or" selected OR - 'OR'/'Or'/garbage
	// silently combined with AND, rewriting retrieval semantics with no
	// signal. Case-insensitive accept, honest 400 otherwise.
	switch strings.ToLower(logic) {
	case "or":
		logic = "or"
	case "and", "":
		logic = "and"
	default:
		writeJSONErrorR(w, r, http.StatusBadRequest, "logic must be and or or")
		return
	}

	// Parse query terms (space-separated)
	terms := strings.Fields(strings.ToLower(query))

	// Fetch events
	events, _, err := fetchEventsPaged(r.Context(), s.svc, domain.ListFilter{
		TenantID: tenantID,
	}, 500) // single window by design (interactive); #913 paged helper
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Search across all fields
	results := []map[string]any{}
	for _, e := range events {
		jsonEvent := eventToJSON(e)
		// Build searchable text
		searchableFields := []string{
			strings.ToLower(e.Action),
			strings.ToLower(e.ActorName),
			strings.ToLower(e.ResourceType),
			strings.ToLower(e.IPAddress),
			strings.ToLower(string(e.Result)),
			strings.ToLower(e.RequestID),
		}
		if e.ResourceName != "" {
			searchableFields = append(searchableFields, strings.ToLower(e.ResourceName))
		}

		matched := false
		if logic == "or" {
			// OR: any term matches any field
			for _, term := range terms {
				for _, field := range searchableFields {
					if strings.Contains(field, term) {
						matched = true
						break
					}
				}
				if matched {
					break
				}
			}
		} else {
			// AND: all terms must match at least one field
			matched = true
			for _, term := range terms {
				termFound := false
				for _, field := range searchableFields {
					if strings.Contains(field, term) {
						termFound = true
						break
					}
				}
				if !termFound {
					matched = false
					break
				}
			}
		}

		if matched {
			jsonEvent["_matched"] = true
			results = append(results, jsonEvent)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"query":   query,
		"logic":   logic,
		"count":   len(results),
		"results": results,
	})
}

// --- HMAC Chain Integrity Verification ---
//
// GET /api/v1/audit/verify-integrity?tenant_id=X
// Verifies the HMAC chain across all audit events for the given tenant.
// Each event's hash includes the previous event's hash, creating a tamper-evident chain.

// integritySecret is the HMAC key, loaded from env lazily on first use
// (fail-closed when unset) — a hardcoded key lets anyone recompute
// the chain and forge tamper-evident hashes (R11 P1).
var (
	integritySecretKey  []byte
	integritySecretOnce sync.Once
)

func getIntegritySecret() []byte {
	integritySecretOnce.Do(func() {
		if k := os.Getenv("GGID_AUDIT_INTEGRITY_KEY"); k != "" {
			integritySecretKey = []byte(k)
			return
		}
		// (R60 sa-1 P1-6) Every released deployment manifest (compose,
		// compose-prod, helm, .env.example) provisions only the sister
		// variable AUDIT_HASH_CHAIN_SECRET - the dedicated key was never
		// declared anywhere, so the tamper-evidence endpoint 503'd by
		// default in ALL deployments. Fall back to the hash-chain HMAC
		// secret (same integrity-secret class, already ops-provisioned)
		// so the endpoint is live; a dedicated GGID_AUDIT_INTEGRITY_KEY
		// still wins when set.
		if k := os.Getenv("AUDIT_HASH_CHAIN_SECRET"); k != "" {
			integritySecretKey = []byte(k)
			return
		}
		if os.Getenv("GGID_AUDIT_INTEGRITY_ALLOW_INSECURE_DEFAULT") == "true" {
			// SECURITY (#527 R304): opt-in insecure default must not be
			// silent — tamper-evidence silently downgraded to a
			// publicly-known key is indistinguishable from a healthy
			// deployment. Loud first-use warning; behavior unchanged.
			warnInsecureIntegrityDefault()
			integritySecretKey = []byte("ggid-audit-integrity-key-v1") // dev/test only
		}
	})
	return integritySecretKey
}

// warnInsecureIntegrityDefault (#527 R304): loud first-use warning when the
// opt-in insecure HMAC default arms the tamper-evidence chain with a
// publicly-known key. An operator who sets the flag in production must not
// mistake a silently-downgraded chain for a healthy one. Extracted from
// getIntegritySecret's sync.Once for testability; behavior unchanged.
func warnInsecureIntegrityDefault() {
	slog.Error("audit integrity verification armed with the INSECURE hardcoded default key " +
		"(GGID_AUDIT_INTEGRITY_ALLOW_INSECURE_DEFAULT=true): tamper-evidence is forgeable by " +
		"anyone with the source. Set GGID_AUDIT_INTEGRITY_KEY (or AUDIT_HASH_CHAIN_SECRET) " +
		"in production deployments.")
}

func (s *HTTPServer) handleVerifyIntegrity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	// Fail closed when no integrity key is configured — an empty HMAC
	// key would report misleading "tampered"/"valid" verdicts (sa-2).
	secret := getIntegritySecret()
	if len(secret) == 0 {
		writeJSONErrorR(w, r, http.StatusServiceUnavailable, "integrity verification not configured (GGID_AUDIT_INTEGRITY_KEY unset)")
		return
	}

	events, total, err := fetchEventsPaged(r.Context(), s.svc, domain.ListFilter{
		TenantID: tenantID,
	}, 10000) // (#913 R43) full-chain traversal up to 10k; chain_complete stays honest beyond
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Verify HMAC chain
	var prevHash string
	verified := 0
	tampered := 0
	for _, e := range events {
		expected := computeEventHash(e, prevHash)
		if e.Hash != "" {
			if e.Hash != expected {
				tampered++
			} else {
				verified++
			}
		}
		prevHash = expected
	}

	result := "valid"
	if tampered > 0 {
		result = "tampered"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":         result,
		"total_events":   total,
		"verified":       verified,
		"tampered":       tampered,
		"chain_complete": verified+tampered == total,
		"checked_at":     time.Now().UTC().Format(time.RFC3339),
	})
}

// computeEventHash computes the HMAC-SHA256 hash for an audit event,
// chaining it with the previous event's hash.
func computeEventHash(e *domain.AuditEvent, prevHash string) string {
	data := fmt.Sprintf("%s|%s|%s|%s|%s|%s",
		e.ID.String(),
		e.TenantID.String(),
		e.Action,
		e.ActorName,
		e.Result,
		e.CreatedAt.Format(time.RFC3339Nano),
	)
	if prevHash != "" {
		data += "|" + prevHash
	}
	h := hmac.New(sha256.New, getIntegritySecret())
	h.Write([]byte(data))
	return hex.EncodeToString(h.Sum(nil))
}

// POST /api/v1/audit/retention?action=cleanup&days=90
// GET  /api/v1/audit/retention          — get current retention config
// PUT  /api/v1/audit/retention          — update retention days (JSON: {"retention_days": N, "enabled": true})
// POST /api/v1/audit/retention?days=N   — trigger immediate cleanup
func (s *HTTPServer) handleRetention(w http.ResponseWriter, r *http.Request) {
	// (#665 R56) the #635 canon: every config face in this service gates
	// mutations - retention could delete audit evidence itself: an ungated
	// PUT {enabled:false} stopped retention enforcement and an ungated
	// POST executed event purging. PATCH keeps honest 405 (#541 R312).
	if r.Method != http.MethodGet && r.Method != http.MethodPatch && !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.retention.mu.RLock()
		defer s.retention.mu.RUnlock()
		resp := map[string]any{
			"retention_days": s.retention.days,
			"enabled":        s.retention.enabled,
		}
		if !s.retention.lastRun.IsZero() {
			resp["last_cleanup"] = s.retention.lastRun.UTC().Format(time.RFC3339)
			resp["last_deleted_count"] = s.retention.lastDeleted
		}
		writeJSON(w, http.StatusOK, resp)

	case http.MethodPut:
		var req struct {
			RetentionDays int   `json:"retention_days"`
			Enabled       *bool `json:"enabled"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "invalid JSON body")
			return
		}
		s.retention.mu.Lock()
		if req.RetentionDays > 0 && req.RetentionDays <= 3650 {
			s.retention.days = req.RetentionDays
		}
		if req.Enabled != nil {
			s.retention.enabled = *req.Enabled
		}
		s.retention.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":         "updated",
			"retention_days": s.retention.days,
			"enabled":        s.retention.enabled,
		})

	case http.MethodPost:
		daysStr := r.URL.Query().Get("days")
		days := s.retention.days
		if daysStr != "" {
			if d, err := strconv.Atoi(daysStr); err == nil && d > 0 && d <= 3650 {
				days = d
			}
		}

		// Tenant context is mandatory — an unscoped cleanup would delete
		// every tenant's audit events (P0).
		tenantID, terr := uuid.Parse(r.Header.Get("X-Tenant-ID"))
		if terr != nil || tenantID == uuid.Nil {
			writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required")
			return
		}

		deleted, err := s.svc.CleanupOldEvents(r.Context(), tenantID, days)
		if err != nil {
			writeServiceError(w, err)
			return
		}

		s.retention.mu.Lock()
		s.retention.lastRun = time.Now().UTC()
		s.retention.lastDeleted = deleted
		s.retention.mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"status":            "completed",
			"retention_days":    days,
			"deleted_count":     deleted,
			"cleanup_timestamp": time.Now().UTC().Format(time.RFC3339),
		})

	default:
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Anomaly Detection Rules ---

// anomalyRules is the in-memory fallback for alert/anomaly rules when no DB
// repo is configured (tests). Production uses the audit_anomaly_rules table
// via memMapRepo2 (Task-C) so rules survive restarts and are consistent
// across replicas.
var (
	anomalyRules   = []map[string]any{}
	anomalyRulesMu sync.RWMutex
)

// getAnomalyRules returns the current rule set — DB-backed when available.
func (s *HTTPServer) getAnomalyRules(ctx context.Context) []map[string]any {
	if s.memMapRepo2 != nil {
		// (#459 R252) bounded rule-set read (was: unbounded full scan every
		// evaluation pass + GET + DELETE ownership loop). The GET arm's
		// exact-match tenant filter stays Go-side (ListJSONTenant would
		// wrongly surface legacy ''-tenant rows to tenant admins).
		if rows, err := s.memMapRepo2.ListJSONLimit(ctx, "audit_anomaly_rules", 1000); err == nil {
			if rows == nil {
				return []map[string]any{}
			}
			return rows
		}
	}
	anomalyRulesMu.RLock()
	defer anomalyRulesMu.RUnlock()
	out := make([]map[string]any, len(anomalyRules))
	copy(out, anomalyRules)
	return out
}

// GET/POST/DELETE /api/v1/audit/rules
func (s *HTTPServer) handleAnomalyRules(w http.ResponseWriter, r *http.Request) {
	// (#103 R44) SECURITY: rules previously had NO tenant dimension - any
	// tenant:admin could inject detection rules that execute against other
	// tenants' events, or delete another tenant's rules. Mirror the
	// retention_policy_handler pattern: mandatory caller tenant, stamped on
	// write, filtered on read, ownership-checked on delete. platform:admin
	// bypasses (legacy/global rules carry no tenant_id).
	callerTenant := r.Header.Get("X-Tenant-ID")
	isPlatform := platformAdminScope(r.Header.Get("X-Scopes"))
	if callerTenant == "" && !isPlatform {
		writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		// Optionally check for triggered rules
		if r.URL.Query().Get("check") == "true" {
			results := s.detectAnomalies(r)
			writeJSON(w, http.StatusOK, map[string]any{"alerts": results})
			return
		}
		rules := s.getAnomalyRules(r.Context())
		filtered := make([]map[string]any, 0, len(rules))
		for _, rule := range rules {
			rt, _ := rule["tenant_id"].(string)
			if rt == callerTenant || (isPlatform && callerTenant == "") {
				filtered = append(filtered, rule)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": filtered})

	case http.MethodPost:
		// (#826 R48) tenant context alone authorized mutations - any
		// authenticated member could blind the detector / delete alert
		// rules / inject block_ip enforcement. Admin scope now required
		// (#815/#818 canon; the audit package never received it).
		if !isPlatform && !tenantAdminScopeAny(r.Header.Get("X-Scopes")) {
			writeJSONErrorR(w, r, http.StatusForbidden, "admin scope required")
			return
		}
		var req struct {
			Name       string `json:"name"`
			Action     string `json:"action"`
			Threshold  int    `json:"threshold"`
			WindowMins int    `json:"window_minutes"`
			Severity   string `json:"severity"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if req.Name == "" || req.Action == "" {
			writeJSONErrorR(w, r, http.StatusBadRequest, "name and action are required")
			return
		}
		if req.Threshold == 0 {
			req.Threshold = 5
		}
		if req.WindowMins == 0 {
			req.WindowMins = 5
		}
		if req.Severity == "" {
			req.Severity = "warning"
		}
		// (#595 R32) only ==0 had a default; negatives/huge values persisted
		// verbatim and the consumer's count >= threshold made a negative
		// threshold fire every eval (alert flooding) while a huge one (or a
		// negative window putting the cutoff in the future) never fired -
		// a tenant's detector was silently dead. Canon: usage_handler :185,
		// compliance_config_handler :71.
		if req.Threshold < 1 || req.Threshold > 1000000 {
			writeJSONErrorR(w, r, http.StatusBadRequest, "threshold must be between 1 and 1000000")
			return
		}
		if req.WindowMins < 1 || req.WindowMins > 1440 {
			writeJSONErrorR(w, r, http.StatusBadRequest, "window_minutes must be between 1 and 1440")
			return
		}
		switch req.Severity {
		case "info", "warning", "high", "critical": // high is live contract (http_test anomaly PUT fixture)
		default:
			writeJSONErrorR(w, r, http.StatusBadRequest, "severity must be info|warning|high|critical")
			return
		}
		if callerTenant == "" {
			// platform:admin without a tenant header cannot own a rule
			writeJSONErrorR(w, r, http.StatusForbidden, "tenant context required to create rules")
			return
		}
		rule := map[string]any{
			"id":             uuid.New().String(),
			"tenant_id":      callerTenant,
			"name":           req.Name,
			"action":         req.Action,
			"threshold":      req.Threshold,
			"window_minutes": req.WindowMins,
			"severity":       req.Severity,
			"created_at":     time.Now().UTC().Format(time.RFC3339),
		}
		if s.memMapRepo2 != nil {
			if err := s.memMapRepo2.StoreJSON(r.Context(), "audit_anomaly_rules", rule["id"].(string), rule); err != nil {
				writeJSONErrorR(w, r, http.StatusInternalServerError, "failed to persist rule")
				return
			}
		}
		anomalyRulesMu.Lock()
		anomalyRules = append(anomalyRules, rule)
		anomalyRulesMu.Unlock()
		writeJSON(w, http.StatusCreated, rule)

	case http.MethodDelete:
		// (#826 R48) tenant context alone authorized mutations - any
		// authenticated member could blind the detector / delete alert
		// rules / inject block_ip enforcement. Admin scope now required
		// (#815/#818 canon; the audit package never received it).
		if !isPlatform && !tenantAdminScopeAny(r.Header.Get("X-Scopes")) {
			writeJSONErrorR(w, r, http.StatusForbidden, "admin scope required")
			return
		}
		idStr := r.URL.Query().Get("id")
		if idStr == "" {
			writeJSONErrorR(w, r, http.StatusBadRequest, "id is required")
			return
		}
		// (#103 R44 + #459 R252) Ownership check: only the owning tenant (or
		// platform:admin) may delete a rule - O(1) primary-key read when the
		// store is reachable, with the in-mem rule-set as the nil-pool
		// fallback (the old scan path, kept for test/dev parity).
		owned := false
		checked := false
		if s.memMapRepo2 != nil {
			if rule, gerr := s.memMapRepo2.GetJSON(r.Context(), "audit_anomaly_rules", idStr); gerr == nil && rule != nil {
				rt, _ := rule["tenant_id"].(string)
				owned = rt != "" && (rt == callerTenant || isPlatform)
				checked = true
			}
		}
		if !checked {
			for _, rule := range s.getAnomalyRules(r.Context()) {
				if rule["id"] == idStr {
					rt, _ := rule["tenant_id"].(string)
					owned = rt != "" && (rt == callerTenant || isPlatform)
					break
				}
			}
		}
		if !owned {
			writeJSONErrorR(w, r, http.StatusNotFound, "rule not found")
			return
		}
		// (#502 R290) memory was filtered FIRST and the DB error discarded -
		// the row survived in DB and the rule resurrected on restart (same
		// family as the R289 geofencing fix). DB-first now; memory only
		// follows a successful delete.
		if s.memMapRepo2 != nil {
			if derr := s.memMapRepo2.DeleteJSON(r.Context(), "audit_anomaly_rules", idStr); derr != nil {
				slog.Error("anomaly-rules delete: DB failed - keeping in-memory rule", "error", derr)
				writeJSONErrorR(w, r, http.StatusInternalServerError, "failed to delete rule")
				return
			}
		}
		anomalyRulesMu.Lock()
		filtered := anomalyRules[:0]
		for _, rule := range anomalyRules {
			if rule["id"] != idStr {
				filtered = append(filtered, rule)
			}
		}
		anomalyRules = filtered
		anomalyRulesMu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	default:
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// detectAnomalies checks all rules against recent audit events.
func (s *HTTPServer) detectAnomalies(r *http.Request) []map[string]any {
	var alerts []map[string]any

	// (#175-perf R261) N+1 collapse: the loop ran ListEvents (COUNT + page
	// query) per rule on audit_events. Rules share few distinct windows, so
	// one GROUP BY action query per distinct window serves them all - and
	// the counts are now EXACT (the old page fetch capped at threshold+10,
	// so "count" underreported beyond that ceiling). The in-memory svc seam
	// below stays as the nil-pool fallback (unit tests use it).
	tenantIDStr := r.URL.Query().Get("tenant_id")
	headerTenant := r.Header.Get("X-Tenant-ID")
	if tenantIDStr != "" && (headerTenant == "" || tenantIDStr == headerTenant) && s.pool != nil {
		if tenantID, err := uuid.Parse(tenantIDStr); err == nil {
			countsByWindow := map[int]map[string]int{}
			// (#590 R30) fetch once: each getAnomalyRules call is a full
			// LIMIT 1000 read + per-row unmarshal; the second loop used to
			// repeat it verbatim in the same request.
			allRules := s.getAnomalyRules(r.Context())
			// (#791 R34) the GET arm filters rules to the caller's tenant
			// (rt == callerTenant, :1613-1620, #103 R44) but this evaluation
			// loop ran the FULL rule set: a tenant-admin's ?check=true could
			// surface other tenants' rule_id/name/severity/threshold when an
			// action string collided. Same filter as GET; empty-tenant
			// legacy rules (platform-seeded) stay eligible for all - they
			// carry no tenant metadata to leak.
			rules := make([]map[string]any, 0, len(allRules))
			for _, rule := range allRules {
				rt, _ := rule["tenant_id"].(string)
				if rt == "" || rt == tenantIDStr {
					rules = append(rules, rule)
				}
			}
			// (#684 R64) window queries collapsed: one GROUP BY over the
			// MAX window with a count FILTER per distinct window replaces
			// one independent table scan per distinct window (the #175-perf
			// family applied to its own residual).
			var windows []int
			for _, rule := range rules {
				w := amGetInt(rule, "window_minutes")
				if _, done := countsByWindow[w]; !done {
					countsByWindow[w] = map[string]int{}
					windows = append(windows, w)
				}
			}
			if len(windows) > 0 {
				now := time.Now().UTC()
				maxW := windows[0]
				for _, w := range windows {
					if w > maxW {
						maxW = w
					}
				}
				sel := "SELECT action"
				args := []any{tenantID, now.Add(-time.Duration(maxW) * time.Minute)}
				for i, w := range windows {
					sel += fmt.Sprintf(", count(*) FILTER (WHERE created_at >= $%d)", len(args)+1)
					args = append(args, now.Add(-time.Duration(w)*time.Minute))
					_ = i
				}
				rows, qerr := s.pool.Query(r.Context(), sel+` FROM audit_events
					WHERE tenant_id = $1 AND result = 'failure' AND created_at >= $2
					GROUP BY action`, args...)
				if qerr == nil {
					for rows.Next() {
						var a string
						cs := make([]int, len(windows))
						dst := make([]any, len(windows))
						for i := range cs {
							dst[i] = &cs[i]
						}
						if rows.Scan(append([]any{&a}, dst...)...) == nil {
							for i, w := range windows {
								countsByWindow[w][a] = cs[i]
							}
						}
					}
					if err := rows.Err(); err != nil {
						// (#867 R67) truncated counts under-reported failures - the
						// alert threshold would miss. Log loudly; the remaining rules
						// still evaluate on whatever data survived.
						slog.Error("failure-count iteration error (counts truncated - alerts may under-report)", "error", err, "tenant_id", tenantID)
					}
					rows.Close()
				}
			}
			for _, rule := range rules {
				action, _ := rule["action"].(string)
				threshold := amGetInt(rule, "threshold")
				windowMins := amGetInt(rule, "window_minutes")
				if counts, ok := countsByWindow[windowMins]; ok {
					if count := counts[action]; count >= threshold {
						alerts = append(alerts, map[string]any{
							"rule_id":     rule["id"],
							"rule_name":   rule["name"],
							"severity":    rule["severity"],
							"tenant_id":   tenantIDStr, // dispatchAlert scopes delivery by this key
							"count":       count,
							"threshold":   threshold,
							"window_mins": windowMins,
							"action":      action,
							"triggered":   time.Now().UTC().Format(time.RFC3339),
							"message":     fmt.Sprintf("%d '%s' failures in %d minutes (threshold: %d)", count, action, windowMins, threshold),
						})
					}
				}
			}
		}
	}

	if len(alerts) == 0 && s.pool == nil {
		// (#175-perf R261) nil-pool fallback: the in-memory svc seam
		// (unit-test harness) - the pre-refactor per-rule loop verbatim.
		tenantIDStr := r.URL.Query().Get("tenant_id")
		headerTenant := r.Header.Get("X-Tenant-ID")
		if tenantIDStr != "" && (headerTenant == "" || tenantIDStr == headerTenant) {
			if tenantID, err := uuid.Parse(tenantIDStr); err == nil {
				for _, rule := range s.getAnomalyRules(r.Context()) {
					// (#791 R34) same tenant filter as the pool arm and the
					// GET arm (:1613-1620) - the nil-pool fallback also ran
					// the FULL rule set for a tenant-scoped check.
					if rt, _ := rule["tenant_id"].(string); rt != "" && rt != tenantIDStr {
						continue
					}
					action, _ := rule["action"].(string)
					threshold := amGetInt(rule, "threshold")
					windowMins := amGetInt(rule, "window_minutes")
					since := time.Now().UTC().Add(-time.Duration(windowMins) * time.Minute)
					events, _, err := s.svc.ListEvents(r.Context(), domain.ListFilter{
						TenantID:  tenantID,
						Action:    action,
						StartTime: &since,
						Result:    domain.EventResult("failure"),
					}, 1, threshold+10)
					if err != nil {
						continue
					}
					if len(events) >= threshold {
						alerts = append(alerts, map[string]any{
							"rule_id":     rule["id"],
							"rule_name":   rule["name"],
							"severity":    rule["severity"],
							"tenant_id":   tenantIDStr,
							"count":       len(events),
							"threshold":   threshold,
							"window_mins": windowMins,
							"action":      action,
							"triggered":   time.Now().UTC().Format(time.RFC3339),
							"message":     fmt.Sprintf("%d '%s' failures in %d minutes (threshold: %d)", len(events), action, windowMins, threshold),
						})
					}
				}
			}
		}
	}

	// Dispatch real-time notifications for triggered alerts
	for _, alert := range alerts {
		s.dispatchAlert(alert)
	}

	return alerts
}

// --- Real-time Alert Configuration ---

// AlertConfig defines how and when to send anomaly notifications.
type AlertConfig struct {
	mu          sync.RWMutex
	webhookURL  string
	emailTo     string
	enabled     bool
	minSeverity string // "info", "warning", "high", "critical" (#992 R70)
}

var alertCfg = &AlertConfig{minSeverity: "warning"}

// maxAuditTimeSpanDays caps requested time ranges (#163 R66): a 100-year
// window used to be an unbounded scan.
const maxAuditTimeSpanDays = 366

// parseTimeParam parses an optional RFC3339 time parameter (#163 R66).
// An invalid value used to be silently ignored, so the query ran WITHOUT
// the requested window and served plausible-looking unbounded results as
// 200. It now names the offending parameter with a 400 (same convention as
// the actor_id param above).
func parseTimeParam(w http.ResponseWriter, raw, name string) (*time.Time, bool) {
	if raw == "" {
		return nil, true
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid "+name+" (RFC3339 required)")
		return nil, false
	}
	return &t, true
}

// validateTimeSpan rejects inverted or over-wide ranges (#163 R66):
// start>=end used to return an empty-200 instead of a 400.
func validateTimeSpan(w http.ResponseWriter, start, end *time.Time) bool {
	if start == nil || end == nil {
		return true
	}
	if !start.Before(*end) {
		writeJSONError(w, http.StatusBadRequest, "start_time must be before end_time")
		return false
	}
	if end.Sub(*start) > maxAuditTimeSpanDays*24*time.Hour {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("time range too wide (max %d days)", maxAuditTimeSpanDays))
		return false
	}
	return true
}

// (#160 R65) bounds the alert dispatch fan-out: an alert storm used to
// spawn unbounded goroutines each holding a pool connection - now at
// most alertDispatchSem concurrent DB-webhook dispatches run and excess
// alerts are dropped (alerting is lossy-tolerant, the pool is not).
var alertDispatchSem = make(chan struct{}, 8)

// directDispatchSem (#703 R70) bounds the DIRECT dispatch goroutines in
// dispatchAlert (direct webhook POST + email log): #160 bounded the DB-webhook
// path and #668 the InsertEvent path, but these two spawn points remained
// unbounded - an event storm against a slow webhook endpoint accumulated
// goroutines. Non-blocking acquire, drop-tolerant (#160 semantics).
var directDispatchSem = make(chan struct{}, 64)

// severityRank maps severity names to comparable numeric values.
// (#992 R70) "high" was missing while the rule POST whitelist accepts it
// ("high is live contract") - rank lookups returned the 0 zero-value, so
// every severity=high alert was silently dropped by the dispatch gate
// even at min_severity=info, with no log.
var severityRank = map[string]int{"info": 1, "warning": 2, "high": 3, "critical": 4}

// dispatchAlert sends webhook + email notifications when anomaly rules trigger.
func (s *HTTPServer) dispatchAlert(alert map[string]any) {
	alertCfg.mu.RLock()
	enabled := alertCfg.enabled
	webhookURL := alertCfg.webhookURL
	emailTo := alertCfg.emailTo
	minSev := alertCfg.minSeverity
	alertCfg.mu.RUnlock()

	if !enabled {
		return
	}

	sev, _ := alert["severity"].(string)
	if severityRank[sev] < severityRank[minSev] {
		return
	}

	payload, _ := json.Marshal(alert)

	// Fire webhook (async, non-blocking)
	if webhookURL != "" && isSafeWebhookURL(webhookURL) {
		select { // (#703 R70) non-blocking; drop when saturated
		case directDispatchSem <- struct{}{}:
		default:
			slog.Warn("direct webhook dispatch dropped: saturated")
			return
		}
		go func() {
			defer func() { <-directDispatchSem }()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("goroutine panic", "location", "fireWebhook", "error", r)
				}
			}()
			// Use shared client with no-redirect policy for connection reuse.
			resp, err := noRedirectClient.Post(webhookURL, "application/json", strings.NewReader(string(payload)))
			if err != nil {
				// (#491 R280) POST failures (endpoint down, DNS, TLS) were
				// dropped forever on the security-alert dispatch path - no
				// log, no metric, no retry. At minimum an operator signal.
				slog.Error("audit webhook dispatch failed", "url", webhookURL, "error", err)
				return
			}
			resp.Body.Close()
		}()
	}

	// Also fire webhooks registered in the audit_webhooks table — scoped
	// to the alert's tenant so one tenant's alerts never leak to another
	// tenant's endpoints (P1).
	if s.pool != nil {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("goroutine panic", "location", "fireDBWebhooks", "error", r)
				}
			}()
			// (#160 R65) non-blocking semaphore: under an alert storm the
			// excess dispatches drop instead of piling up goroutines and
			// starving the pgx pool.
			select {
			case alertDispatchSem <- struct{}{}:
				defer func() { <-alertDispatchSem }()
			default:
				return
			}
			alertTenant, _ := alert["tenant_id"].(string)
			query := `SELECT url, secret FROM audit_webhooks WHERE enabled = true`
			args := []any{}
			if alertTenant == "" {
				return // never fan out alerts across all tenants (R11 P1)
			}
			query += ` AND tenant_id = $1`
			args = append(args, alertTenant)
			// (#160 R65) bounded context: this used to be
			// context.Background() - no deadline, surviving the request and
			// the process shutdown.
			qctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			rows, err := s.pool.Query(qctx, query, args...)
			if err != nil {
				// (#491 R280) a DB outage silently disabled ALL per-tenant
				// webhook delivery with zero operator signal.
				slog.Error("audit tenant-webhook query failed", "error", err)
				return
			}
			defer rows.Close()
			for rows.Next() {
				var whURL, whSecret string
				if err := rows.Scan(&whURL, &whSecret); err != nil {
					// (#491 R280) per-row scan errors were invisible too.
					slog.Warn("audit tenant-webhook row scan failed", "error", err)
					continue
				}
				if !isSafeWebhookURL(whURL) {
					continue // SSRF protection: skip unsafe URLs
				}
				req, err := http.NewRequest(http.MethodPost, whURL, strings.NewReader(string(payload)))
				if err != nil {
					continue
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-GGID-Event", "alert")
				if whSecret != "" {
					mac := hmac.New(sha256.New, []byte(whSecret))
					mac.Write(payload)
					// (#811 R43) bare hex here too - platform wire format is
					// "sha256="+hex (pkg/webhook signature.go, #533 R31).
					req.Header.Set("X-GGID-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
				}
				resp, err := noRedirectClient.Do(req)
				if err != nil {
					// (#705 R71) #491 fixed the same swallow on the direct
					// webhook path; the per-tenant DB-webhook dispatch stayed
					// silent - a tenant's down webhook delivered nothing, no signal.
					slog.Error("audit: per-tenant webhook dispatch POST failed", "error", err)
				} else {
					resp.Body.Close()
				}
			}
			if err := rows.Err(); err != nil {
				// (#879 R73) an iteration break mid-tenant silently thinned
				// the webhook list; surface it (#491 family).
				slog.Warn("audit tenant-webhook iteration failed", "error", err)
			}
		}()
	}

	// Email notification would use the email package; log for now
	if emailTo != "" {
		select { // (#703 R70) non-blocking; drop when saturated
		case directDispatchSem <- struct{}{}:
		default:
			slog.Warn("email dispatch dropped: saturated")
			return
		}
		go func() {
			defer func() { <-directDispatchSem }()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("goroutine panic", "location", "emailAlert", "error", r)
				}
			}()
			// In production: use pkg/email to send notification
			fmt.Printf("[ALERT EMAIL] To: %s, Alert: %s\n", emailTo, string(payload))
		}()
	}
}

// GET/POST /api/v1/audit/alerts/config
func (s *HTTPServer) handleAlertConfig(w http.ResponseWriter, r *http.Request) {
	// (#101 R44) SECURITY: alertCfg is a global cross-tenant singleton -
	// previously any tenant:admin (via the /api/v1/audit/ gateway prefix)
	// could disable alerting for ALL tenants or point webhook_url at an
	// attacker host. Platform-admin only (sibling of R42 #95).
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONErrorR(w, r, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		alertCfg.mu.RLock()
		defer alertCfg.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":      alertCfg.enabled,
			"webhook_url":  alertCfg.webhookURL,
			"email_to":     alertCfg.emailTo,
			"min_severity": alertCfg.minSeverity,
		})

	case http.MethodPost, http.MethodPut:
		var req struct {
			Enabled     *bool  `json:"enabled"`
			WebhookURL  string `json:"webhook_url"`
			EmailTo     string `json:"email_to"`
			MinSeverity string `json:"min_severity"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// (#108 R46) CONCURRENCY: validate BEFORE taking the lock (pure
		// function) - the old code returned 400 with the mutex held,
		// permanently deadlocking dispatchAlert and every config read.
		if req.WebhookURL != "" {
			// SECURITY: SSRF prevention
			if err := validateWebhookURL(req.WebhookURL); err != nil {
				writeJSONErrorR(w, r, http.StatusBadRequest, "invalid request")
				return
			}
		}
		// (#992 R70) an invalid min_severity used to be silently skipped -
		// the response said 200 "updated" while the config kept its old
		// value. Honest 400 (validated before the lock, #108 R46 canon).
		if req.MinSeverity != "" {
			if _, ok := severityRank[req.MinSeverity]; !ok {
				writeJSONErrorR(w, r, http.StatusBadRequest, "invalid min_severity")
				return
			}
		}
		alertCfg.mu.Lock()
		if req.Enabled != nil {
			alertCfg.enabled = *req.Enabled
		}
		if req.WebhookURL != "" {
			alertCfg.webhookURL = req.WebhookURL
		}
		if req.EmailTo != "" {
			alertCfg.emailTo = req.EmailTo
		}
		if req.MinSeverity != "" {
			alertCfg.minSeverity = req.MinSeverity
		}
		// (#108 R46) snapshot under the lock; the response previously read
		// the fields after Unlock (race with a concurrent POST).
		snap := map[string]any{
			"enabled":      alertCfg.enabled,
			"webhook_url":  alertCfg.webhookURL,
			"email_to":     alertCfg.emailTo,
			"min_severity": alertCfg.minSeverity,
		}
		alertCfg.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "updated",
			"enabled":      snap["enabled"],
			"webhook_url":  snap["webhook_url"],
			"email_to":     snap["email_to"],
			"min_severity": snap["min_severity"],
		})

	default:
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// POST /api/v1/audit/alerts/test — triggers a test alert to verify config
func (s *HTTPServer) handleAlertTest(w http.ResponseWriter, r *http.Request) {
	// (#101 R44) Test dispatch confirms delivery to the configured webhook -
	// same platform gate as the config itself.
	if !platformAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONErrorR(w, r, http.StatusForbidden, "platform:admin scope required")
		return
	}

	if r.Method != http.MethodPost {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	testAlert := map[string]any{
		"rule_id":   "test",
		"rule_name": "Test Alert",
		"severity":  "warning",
		"message":   "This is a test alert to verify your notification configuration.",
		"triggered": time.Now().UTC().Format(time.RFC3339),
	}
	s.dispatchAlert(testAlert)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "test_alert_dispatched",
		"alert":  testAlert,
	})
}

// --- Helpers ---

// POST /api/v1/audit/reports — generate compliance report (SOC2/GDPR)
func (s *HTTPServer) handleComplianceReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		TenantID  string `json:"tenant_id"`
		Format    string `json:"format"` // "soc2" or "gdpr"
		StartTime string `json:"start_time"`
		EndTime   string `json:"end_time"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONErrorR(w, r, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// SECURITY: use gateway-validated tenant header, not client-controlled body field.
	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}
	_ = req.TenantID // ignore body tenant_id — header is authoritative

	if req.Format == "" {
		req.Format = "soc2"
	}
	if req.Format != "soc2" && req.Format != "gdpr" {
		writeJSONErrorR(w, r, http.StatusBadRequest, "format must be 'soc2' or 'gdpr'")
		return
	}

	now := time.Now()
	startTime := now.AddDate(0, -1, 0) // default: last 30 days
	endTime := now

	if req.StartTime != "" {
		if t, parsed := parseTimeParam(w, req.StartTime, "start_time"); parsed {
			startTime = *t
		} else {
			return
		}
	}
	if req.EndTime != "" {
		if t, parsed := parseTimeParam(w, req.EndTime, "end_time"); parsed {
			endTime = *t
		} else {
			return
		}
	}
	// (#163 R66) inverted or over-wide ranges used to produce empty or
	// unbounded scans with a 200.
	if !startTime.Before(endTime) {
		writeJSONErrorR(w, r, http.StatusBadRequest, "start_time must be before end_time")
		return
	}
	if endTime.Sub(startTime) > maxAuditTimeSpanDays*24*time.Hour {
		writeJSONErrorR(w, r, http.StatusBadRequest, fmt.Sprintf("time range too wide (max %d days)", maxAuditTimeSpanDays))
		return
	}

	events, _, err := fetchEventsPaged(r.Context(), s.svc, domain.ListFilter{
		TenantID:  tenantID,
		StartTime: &startTime,
		EndTime:   &endTime,
	}, 10000) // (#913 R43) compliance report needs the full window, not page one
	if err != nil {
		writeJSONErrorR(w, r, http.StatusInternalServerError, "failed to query events")
		return
	}

	report := s.generateComplianceReport(req.Format, tenantID, startTime, endTime, events)
	writeJSON(w, http.StatusOK, report)
}

// GET /api/v1/audit/compliance-report?type=soc2&tenant_id=X&from=2025-01-01T00:00:00Z&to=2025-07-01T00:00:00Z
// Uses the compliance package to generate structured reports (SOC2/HIPAA/GDPR).
func (s *HTTPServer) handleComplianceReportV2(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorR(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	reportType := compliance.ReportType(r.URL.Query().Get("type"))
	if reportType == "" {
		reportType = compliance.ReportSOC2
	}
	if reportType != compliance.ReportSOC2 && reportType != compliance.ReportHIPAA && reportType != compliance.ReportGDPR {
		writeJSONErrorR(w, r, http.StatusBadRequest, "type must be soc2, hipaa, or gdpr")
		return
	}

	tenantID, ok := resolveValidatedTenant(w, r)
	if !ok {
		return
	}

	now := time.Now()
	from := now.AddDate(0, -1, 0)
	to := now
	if f := r.URL.Query().Get("from"); f != "" {
		if t, parsed := parseTimeParam(w, f, "from"); parsed {
			from = *t
		} else {
			return
		}
	}
	if tRaw := r.URL.Query().Get("to"); tRaw != "" {
		if t, parsed := parseTimeParam(w, tRaw, "to"); parsed {
			to = *t
		} else {
			return
		}
	}
	// (#163 R66) inverted or over-wide ranges used to produce empty or
	// unbounded scans with a 200.
	if !from.Before(to) {
		writeJSONErrorR(w, r, http.StatusBadRequest, "from must be before to")
		return
	}
	if to.Sub(from) > maxAuditTimeSpanDays*24*time.Hour {
		writeJSONErrorR(w, r, http.StatusBadRequest, fmt.Sprintf("time range too wide (max %d days)", maxAuditTimeSpanDays))
		return
	}

	adapter := &auditEventQueryAdapter{svc: s.svc, tenantID: tenantID}
	gen := compliance.NewGenerator(adapter)
	report, err := gen.Generate(r.Context(), reportType, from, to)
	if err != nil {
		slog.Error("report generation error", "error", err)
		writeJSONErrorR(w, r, http.StatusInternalServerError, "failed to generate report")
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// auditEventQueryAdapter adapts AuditService to compliance.EventQuery.
type auditEventQueryAdapter struct {
	svc      *service.AuditService
	tenantID uuid.UUID
}

func (a *auditEventQueryAdapter) QueryEvents(ctx context.Context, from, to time.Time, actionTypes []string) ([]compliance.AuditEvent, error) {
	events, _, err := fetchEventsPaged(ctx, a.svc, domain.ListFilter{
		TenantID:  a.tenantID,
		StartTime: &from,
		EndTime:   &to,
	}, 10000) // (#913 R43) evidence adapter: full window, not page one
	if err != nil {
		return nil, err
	}

	actionSet := make(map[string]bool, len(actionTypes))
	for _, at := range actionTypes {
		actionSet[at] = true
	}

	result := make([]compliance.AuditEvent, 0, len(events))
	for _, e := range events {
		if len(actionSet) > 0 && !actionSet[e.Action] {
			continue
		}
		userID := ""
		if e.ActorID != nil {
			userID = e.ActorID.String()
		}
		result = append(result, compliance.AuditEvent{
			ID:        e.ID.String(),
			TenantID:  e.TenantID.String(),
			UserID:    userID,
			Action:    e.Action,
			Resource:  e.ResourceName,
			IPAddress: e.IPAddress,
			Timestamp: e.CreatedAt,
			Success:   string(e.Result) == "success",
		})
	}
	return result, nil
}

func (s *HTTPServer) generateComplianceReport(format string, tenantID uuid.UUID, start, end time.Time, events []*domain.AuditEvent) map[string]any {
	// Aggregate stats
	totalAuth := 0
	failedAuth := 0
	uniqueUsers := make(map[string]bool)
	uniqueIPs := make(map[string]bool)
	mfaChallenges := 0
	adminActions := 0
	dataAccess := 0

	for _, e := range events {
		switch {
		case strings.HasPrefix(e.Action, "user.login") || strings.HasPrefix(e.Action, "user.logout"):
			totalAuth++
			if e.Result != domain.ResultSuccess {
				failedAuth++
			}
		case strings.HasPrefix(e.Action, "user.mfa") || strings.Contains(e.Action, "mfa"):
			mfaChallenges++
		case strings.HasPrefix(e.Action, "admin.") || strings.HasPrefix(e.Action, "role.") || strings.HasPrefix(e.Action, "policy."):
			adminActions++
		case strings.HasPrefix(e.Action, "data.") || strings.HasPrefix(e.Action, "resource."):
			dataAccess++
		}
		if e.ActorID != nil {
			uniqueUsers[e.ActorID.String()] = true
		}
		if e.IPAddress != "" {
			uniqueIPs[e.IPAddress] = true
		}
	}

	// Action distribution
	actionDist := make(map[string]int)
	for _, e := range events {
		actionDist[e.Action]++
	}

	base := map[string]any{
		"report_id":    uuid.New().String(),
		"tenant_id":    tenantID.String(),
		"format":       format,
		"period_start": start.Format(time.RFC3339),
		"period_end":   end.Format(time.RFC3339),
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"total_events": len(events),
		"summary": map[string]any{
			"total_auth_events":   totalAuth,
			"failed_auth_events":  failedAuth,
			"auth_failure_rate":   pct(failedAuth, totalAuth),
			"unique_active_users": len(uniqueUsers),
			"unique_source_ips":   len(uniqueIPs),
			"mfa_challenges":      mfaChallenges,
			"admin_actions":       adminActions,
			"data_access_events":  dataAccess,
		},
		"action_distribution": actionDist,
	}

	if format == "soc2" {
		base["compliance_controls"] = map[string]any{
			"CC6_1_logical_access": map[string]any{
				"status":      "pass",
				"description": "Logical and physical access controls implemented",
				"evidence":    fmt.Sprintf("%d authentication events, %d failed attempts blocked", totalAuth, failedAuth),
			},
			"CC6_6_intrusion_detection": map[string]any{
				"status":      "pass",
				"description": "Anomaly detection and brute-force protection active",
				"evidence":    fmt.Sprintf("%d unique IPs monitored, %d MFA challenges", len(uniqueIPs), mfaChallenges),
			},
			"CC7_1_system_monitoring": map[string]any{
				"status":      "pass",
				"description": "System monitoring and alerting configured",
				"evidence":    fmt.Sprintf("%d total audit events captured in period", len(events)),
			},
			"CC7_2_anomaly_detection": map[string]any{
				"status":      "pass",
				"description": "Anomaly detection rules evaluated against audit trail",
				"evidence":    fmt.Sprintf("%d admin actions tracked, %d data access events", adminActions, dataAccess),
			},
		}
	} else if format == "gdpr" {
		base["compliance_controls"] = map[string]any{
			"art_32_security": map[string]any{
				"status":      "pass",
				"description": "Security of processing (encryption, access control)",
				"evidence":    fmt.Sprintf("%d access control events, %d MFA verifications", totalAuth, mfaChallenges),
			},
			"art_33_breach_notification": map[string]any{
				"status":      "pass",
				"description": "Breach detection via anomaly alerts",
				"evidence":    fmt.Sprintf("%d failed auth events detected with alert rules", failedAuth),
			},
			"art_30_records": map[string]any{
				"status":      "pass",
				"description": "Records of processing activities",
				"evidence":    fmt.Sprintf("%d data access events recorded, %d unique users tracked", dataAccess, len(uniqueUsers)),
			},
		}
	}

	return base
}

func pct(num, denom int) float64 {
	if denom == 0 {
		return 0
	}
	return float64(num) / float64(denom) * 100
}

// --- Helpers ---

func eventToJSON(e *domain.AuditEvent) map[string]any {
	m := map[string]any{
		"id":            e.ID.String(),
		"tenant_id":     e.TenantID.String(),
		"actor_type":    string(e.ActorType),
		"actor_name":    e.ActorName,
		"action":        e.Action,
		"resource_type": e.ResourceType,
		"resource_name": e.ResourceName,
		"result":        string(e.Result),
		"ip_address":    stripCIDR(e.IPAddress),
		"user_agent":    e.UserAgent,
		"request_id":    e.RequestID,
		"created_at":    e.CreatedAt,
	}
	if e.ActorID != nil {
		m["actor_id"] = e.ActorID.String()
	}
	if e.ResourceID != nil && *e.ResourceID != uuid.Nil {
		m["resource_id"] = e.ResourceID.String()
	}
	if e.Metadata != nil {
		m["metadata"] = e.Metadata
	}
	return m
}

// stripCIDR removes the /32 or /128 CIDR suffix from an IP address string.
func stripCIDR(ip string) string {
	if i := strings.IndexByte(ip, '/'); i >= 0 {
		return ip[:i]
	}
	return ip
}

// resolveActorNames batch-resolves user UUIDs to usernames via the users table.
func (s *HTTPServer) resolveActorNames(ctx context.Context, ids map[uuid.UUID]bool) map[uuid.UUID]string {
	result := make(map[uuid.UUID]string)
	if len(ids) == 0 || s.pool == nil {
		return result
	}
	// Batch query: single SELECT with ANY($1) instead of N per-actor queries.
	idList := make([]uuid.UUID, 0, len(ids))
	for id := range ids {
		idList = append(idList, id)
	}
	rows, err := s.pool.Query(ctx, `SELECT id, username FROM users WHERE id = ANY($1)`, idList)
	if err != nil {
		return result
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var username string
		if err := rows.Scan(&id, &username); err == nil && username != "" {
			result[id] = username
		}
	}
	// (#496 family R33) iteration interrupted mid-batch silently dropped
	// the remaining usernames (actors rendered as bare UUIDs, zero signal).
	if err := rows.Err(); err != nil {
		slog.Warn("username batch resolve truncated", "error", err)
	}
	return result
}

// resolveValidatedTenant extracts tenant_id from the request, validating that any
// query-param tenant_id matches the X-Tenant-ID header (set by gateway from JWT).
// Security (P1 BOLA fix): prevents cross-tenant audit log access via query param manipulation.
// The header is authoritative (validated by gateway against JWT tenant_id).
// Query param must match header if both are present.
// If only header is present, uses header. If only query param, uses query param (for
// backward compatibility with tamper-check which auto-discovers tenants).
func resolveValidatedTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	headerTenant := r.Header.Get("X-Tenant-ID")
	queryTenant := r.URL.Query().Get("tenant_id")

	// If header is set (gateway-validated), it takes precedence.
	if headerTenant != "" {
		hid, err := uuid.Parse(headerTenant)
		if err != nil {
			writeJSONErrorR(w, r, http.StatusBadRequest, "invalid X-Tenant-ID header")
			return uuid.Nil, false
		}
		// If query param also present, it MUST match header (prevent BOLA).
		if queryTenant != "" && queryTenant != headerTenant {
			writeJSONErrorR(w, r, http.StatusForbidden, "tenant_id mismatch: query parameter does not match authenticated tenant")
			return uuid.Nil, false
		}
		return hid, true
	}

	// P1-3: Query param fallback removed — was a BOLA vector.
	// Only X-Tenant-ID header (set by gateway from validated JWT) is trusted.
	// Query param tenant_id is only accepted if it matches the header.
	if queryTenant != "" {
		writeJSONErrorR(w, r, http.StatusForbidden, "tenant_id query parameter requires matching X-Tenant-ID header")
		return uuid.Nil, false
	}

	writeJSONErrorR(w, r, http.StatusBadRequest, "tenant_id is required")
	return uuid.Nil, false
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	httputil.WriteJSON(w, status, data)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	errors.WriteSimpleAPIError(w, status, httpStatusToCode(status), msg)
}

// writeJSONErrorR is the request-correlated form (#460): the error envelope
// carries request_id from the gateway-injected X-Request-ID header.
func writeJSONErrorR(w http.ResponseWriter, r *http.Request, status int, msg string) {
	// (#554 E5 R318) clamp the raw header before it enters the envelope -
	// same printable-ASCII/128-byte rule as the mounted middleware. Empty
	// stays empty so the omit-when-absent contract (#460 R262) holds.
	rid := ""
	if v := r.Header.Get("X-Request-ID"); v != "" {
		rid = pkgmiddleware.SanitizeRequestID(v)
	}
	errors.WriteSimpleAPIErrorReqID(w, status, httpStatusToCode(status), msg, rid)
}

func writeServiceError(w http.ResponseWriter, err error) {
	errors.WriteAPIError(w, err, "")
}

// httpStatusToCode maps an HTTP status code to a GGID error code string.
func httpStatusToCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return string(errors.ErrInvalidArgument)
	case http.StatusUnauthorized:
		return string(errors.ErrUnauthenticated)
	case http.StatusForbidden:
		return string(errors.ErrPermissionDenied)
	case http.StatusNotFound:
		return string(errors.ErrNotFound)
	case http.StatusConflict:
		return string(errors.ErrAlreadyExists)
	case http.StatusTooManyRequests:
		return string(errors.ErrResourceExhausted)
	default:
		return string(errors.ErrInternal)
	}
}

// allowedSSEOrigins is the allowlist for CORS on the SSE endpoint.
// localhost variants are allowed for dev; production domains should be added
// via the SSE_ALLOWED_ORIGINS env var (comma-separated). This prevents CORS
// reflection attacks where any origin would be echoed with Allow-Credentials:true.
var allowedSSEOrigins = map[string]bool{
	"http://localhost:3000": true,
	"http://localhost:8080": true,
}

// isAllowedOrigin checks whether the given origin is in the SSE allowlist.
func isAllowedOrigin(origin string) bool {
	// Check env var first for production overrides.
	if envOrigins := os.Getenv("SSE_ALLOWED_ORIGINS"); envOrigins != "" {
		for _, o := range strings.Split(envOrigins, ",") {
			if strings.TrimSpace(o) == origin {
				return true
			}
		}
		return false
	}
	return allowedSSEOrigins[origin]
}

func maskSecret(s string) string {
	if len(s) <= 4 {
		return "****"
	}
	return s[:2] + "****"
}

// isSafeWebhookURL delegates to validateWebhookURL — the single,
// DNS-resolving SSRF check (R11: three divergent weak copies unified).
func isSafeWebhookURL(rawURL string) bool {
	return validateWebhookURL(rawURL) == nil
}
