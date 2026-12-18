// Package server implements the HTTP handler for the Identity Service.
package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/email"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/httputil"
	ggidmw "github.com/ggid/ggid/pkg/middleware"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/idpconfig"
	"github.com/ggid/ggid/services/identity/internal/scim"
	"github.com/ggid/ggid/services/identity/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// applyUsersListPaging (#354 R166, extracted for testability) parses the
// page_size/limit/offset/page query params. page_size and limit are
// aliases capped at 1000; offset at 100000; the page-derived offset gets
// the SAME 100000 cap - page previously overwrote the clamped offset
// unconditionally, so page=999999999 pushed a ~1e12 OFFSET into PG (deep
// scan + per-request COUNT) and MaxInt64 overflowed (n-1)*pageSize
// negative -> PG error surfaced as 500 instead of a 400. Parse errors are
// checked; garbage falls through as page 1.
func applyUsersListPaging(q url.Values, pageSize, offset *int) {
	for _, key := range []string{"page_size", "limit"} { // Console alias
		if v := q.Get(key); v != "" {
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
				if n > 1000 {
					n = 1000 // cap to prevent DoS
				}
				if n > 0 {
					*pageSize = n
				}
			}
		}
	}
	if off := q.Get("offset"); off != "" {
		var n int
		if _, err := fmt.Sscanf(off, "%d", &n); err == nil && n >= 0 && n <= 100000 {
			*offset = n
		}
	}
	if pg := q.Get("page"); pg != "" {
		var n int
		if _, err := fmt.Sscanf(pg, "%d", &n); err == nil && n > 0 && *pageSize > 0 {
			off := (n - 1) * *pageSize
			// MaxInt64 page wraps negative BEFORE the high-side clamp -
			// overflow implies an astronomically deep page, clamp it too.
			if off > 100000 || off < 0 {
				off = 100000
			}
			*offset = off
		}
	}
}

// compile-time interface assertion
var _ http.Handler = (*HTTPHandler)(nil)

// handleTenantOrBranding dispatches /api/v1/tenants (list/create),
// /api/v1/tenants/{id} (detail/delete), and /api/v1/tenants/{id}/branding.
func (h *HTTPHandler) handleTenantOrBranding(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/tenants/resolve" {
		h.handleTenantResolve(w, r)
		return
	}
	// Normalize: /api/v1/tenants and /api/v1/tenants/ both → list/create
	if r.URL.Path == "/api/v1/tenants" || r.URL.Path == "/api/v1/tenants/" {
		h.handleTenantCRUD(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/tenants/")
	rest = strings.TrimRight(rest, "/")
	parts := strings.Split(rest, "/")
	// 1 part → /tenants/{id} → CRUD; 2+ parts → branding/idp-config
	if len(parts) <= 1 {
		h.handleTenantCRUD(w, r)
		return
	}
	// 2 parts: {id}/access → consent; {id}/branding → branding; {id}/suspend, {id}/activate
	if len(parts) >= 2 && parts[1] == "access" {
		h.handleConsentCRUD(w, r)
		return
	}
	if len(parts) == 2 && (parts[1] == "suspend" || parts[1] == "activate") {
		h.handleTenantSuspendActivate(w, r, parts[0], parts[1])
		return
	}
	h.handleBranding(w, r)
}

// HTTPHandler is the HTTP handler for the Identity Service REST API.
type HTTPHandler struct {
	svc              *service.IdentityService
	mux              *http.ServeMux
	brandingStore    *service.BrandingStore
	accessRequestSvc *service.AccessRequestService
	idpConfigSvc     *idpconfig.Service
	// clientIdpConfigSvc manages the social sign-in connectors an OAuth
	// client owns (client_idp_configs).
	clientIdpConfigSvc      *idpconfig.ClientService
	auditPublisher          *audit.Publisher
	scimRepo                *scimTokenRepo
	rebacRepo               *relationTupleRepo
	rebacCache              *rebacCache
	lifecycleRepo           *lifecycleRepo
	lifecycleEngine         *JMLEngine
	dataGovRepo             *dataGovRepo
	abRepo                  *accessBrokerRepo
	journeyRepo             *journeyRepo
	fedRepo                 *federationRepo
	jitRepo                 *jitRepo
	rateLimitRepo           *rateLimitRepo
	dlpPolicyRepo           *dlpRepo
	secretBrokerRepo        *secretBrokerRepo
	consentRepo             *consentRepo
	provisioningWebhookRepo *provisioningWebhookRepo
	hrConnectorRepo         *hrConnectorRepo
	dormantRepo             *dormantRepo
	rlsRepo                 *rlsRepo
	quotaRepo               *quotaRepo
	secretRepo              *secretRepo
	backupRepo              *backupRepo
	notificationRepo        *notificationRepo
	identityPolicyMap       *identityPolicyMapRepo
	devicePostureRepo       *devicePostureRepo
	importJobRepo           *importJobRepo
	pcRepo                  *privilegeCreepRepo
	nhiRiskEngine           *NHIRiskEngine
	privilOpRepo            *privilegedOpRepo
	reviewSchedRepo         *reviewScheduleRepo
	nhiPGRepo               *NHIPGRepo
	nhiRiskPGRepo           *NHIRiskPGRepo
	// emailSender delivers verification mails (#MEDIUM-2). nil when no
	// SMTP_HOST is configured - self-registration then refuses (fail-closed).
	emailSender email.Sender
}

// NewHTTPHandler creates a new HTTP handler with all routes registered.
func NewHTTPHandler(svc *service.IdentityService) *HTTPHandler {
	var pool *pgxpool.Pool
	if svc != nil {
		pool = svc.Pool()
	}
	h := &HTTPHandler{
		svc:                svc,
		brandingStore:      service.NewBrandingStore(pool),
		accessRequestSvc:   service.NewAccessRequestService(service.NewMemoryAccessRequestStore()),
		idpConfigSvc:       idpconfig.NewService(newIdPConfigStore(pool)),
		clientIdpConfigSvc: idpconfig.NewClientService(newClientIdPConfigStore(pool)),
	}
	if natsURL := os.Getenv("NATS_URL"); natsURL != "" {
		if pub, err := audit.NewPublisher(context.Background(), natsURL); err == nil {
			h.auditPublisher = pub
			slog.Info("Identity: audit publisher connected to NATS")
		} else {
			slog.Info("audit publisher disabled", "error", err)
		}
	}
	// (#MEDIUM-2) optional mailer for email-gated self-registration. Built
	// from the repo-wide SMTP_* convention; absent -> self-register refuses
	// with 503 rather than creating a tenant nobody can unlock.
	if os.Getenv("SMTP_HOST") != "" {
		port, _ := strconv.Atoi(os.Getenv("SMTP_PORT"))
		if port == 0 {
			port = 587
		}
		h.emailSender = email.NewSMTPSender(email.Config{
			Host:     os.Getenv("SMTP_HOST"),
			Port:     port,
			Username: os.Getenv("SMTP_USER"),
			Password: os.Getenv("SMTP_PASS"),
			From:     os.Getenv("SMTP_FROM"),
			TLSMode:  os.Getenv("SMTP_TLS_MODE"),
			Timeout:  10 * time.Second,
		})
		slog.Info("Identity: SMTP sender configured")
	}
	if selfRegisterEnabled() && h.emailSender == nil {
		slog.Warn("Identity: IDENTITY_SELF_REGISTER_ENABLED is set but SMTP_HOST is not - self-registration will answer 503")
	}
	if selfRegisterEnabled() {
		slog.Info("Identity: anonymous tenant self-registration is ENABLED (email-gated, credentials disabled until verified)")
	}
	h.registerRoutes()
	// Initialize NHI risk engine (KB-271).
	h.nhiRiskEngine = NewNHIRiskEngine()
	return h
}

func (h *HTTPHandler) registerRoutes() {
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/healthz", h.healthz)
	h.mux.HandleFunc("/readyz", h.readyz)
	h.mux.Handle("/metrics", promhttp.Handler())
	// Public endpoints (no JWT required) for onboarding/login flow
	h.mux.HandleFunc("/api/v1/tenants/resolve", h.handleTenantResolve)
	h.mux.HandleFunc("/api/v1/me/permissions", h.handleMePermissionsWrapper)
	h.mux.HandleFunc("/api/v1/me", h.handleMeWrapper)
	h.mux.HandleFunc("/api/v1/system/initialized", h.handleSystemInitialized)
	h.mux.HandleFunc("/api/v1/system/bootstrap", h.handleSystemBootstrap)
	h.mux.HandleFunc("/api/v1/system/config", h.handleSystemConfig)
	h.mux.HandleFunc("/api/v1/users", h.handleUsers)
	h.mux.HandleFunc("/api/v1/users/", h.handleUserByID)
	h.mux.HandleFunc("/api/v1/users/import", h.handleImportCSV)
	h.mux.HandleFunc("/api/v1/users/export", h.handleExportUsers)
	h.mux.HandleFunc("/api/v1/users/link", h.handleLinkAccount)
	h.mux.HandleFunc("/api/v1/users/unlink", h.handleUnlinkAccount)
	h.mux.HandleFunc("/api/v1/users/import/validate", h.handleImportValidate)
	h.mux.HandleFunc("/api/v1/users/bulk/status", h.handleBulkStatus)

	// Tenant CRUD + branding endpoints
	// Both patterns route to handleTenantOrBranding which dispatches internally
	// to handleTenantCRUD or handleBranding based on path depth.
	h.mux.HandleFunc("/api/v1/tenants", h.handleTenantOrBranding)
	h.mux.HandleFunc("/api/v1/tenants/", h.handleTenantOrBranding)

	// Access request (IGA workflow) endpoints
	h.mux.HandleFunc("/api/v1/access-requests", h.handleAccessRequests)
	h.mux.HandleFunc("/api/v1/access-requests/", h.handleAccessRequests)

	// SCIM 2.0 endpoints
	scimHandler := scim.NewHandler(h.svc)
	scimHandler.RegisterRoutes(h.mux)
	// SCIM Groups also accessible via /api/v1/scim/ prefix (gateway-compatible)
	h.mux.HandleFunc("/api/v1/scim/Groups", scimHandler.HandleGroupsCollectionPublic)
	h.mux.HandleFunc("/api/v1/scim/Groups/", scimHandler.HandleGroupResourcePublic)

	// Impersonation audit trail
	h.mux.HandleFunc("/api/v1/audit/impersonation", h.handleImpersonationAudit)

	// Impersonation Consent System
	h.mux.HandleFunc("/api/v1/impersonate/start", h.handleImpersonation)
	h.mux.HandleFunc("/api/v1/impersonate/end", h.handleImpersonation)
	h.mux.HandleFunc("/api/v1/impersonate/active", h.handleImpersonation)
	// Tenant access consent: handled by /tenants/ dispatcher above (parts[1]=="access")

	// Enhanced user search
	h.mux.HandleFunc("/api/v1/users/search", h.handleUserSearch)

	// JIT provisioning
	h.mux.HandleFunc("/api/v1/users/jit-provision", func(w http.ResponseWriter, r *http.Request) {
		h.handleJITProvision(r.Context(), w, r)
	})
	h.mux.HandleFunc("/api/v1/users/by-attribute", h.handleUserByAttribute)
	h.mux.HandleFunc("/api/v1/users/provision-webhook", h.handleProvisionWebhook)
	h.mux.HandleFunc("/api/v1/users/segments", h.handleUserSegments)
	h.mux.HandleFunc("/api/v1/users/merge-conflicts", h.handleMergeConflicts)
	h.mux.HandleFunc("/api/v1/users/import-csv", h.handleImportCSV)
	h.mux.HandleFunc("/api/v1/users/create-from-template", h.handleCreateFromTemplate)
	h.mux.HandleFunc("/api/v1/users/cleanup-inactive", h.handleCleanupInactive)
	h.mux.HandleFunc("/api/v1/organizations/", h.handleOrgChart)
	h.mux.HandleFunc("/api/v1/users/timeline", h.handleUserTimeline)
	h.mux.HandleFunc("/api/v1/users/bulk-provision", h.handleBulkProvision)
	h.mux.HandleFunc("/api/v1/users/attribute-history", func(w http.ResponseWriter, r *http.Request) {
		uid, err := uuid.Parse(r.URL.Query().Get("user_id"))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "valid user_id query param required")
			return
		}
		// (#401 R207) the raw query param used to reach the handler with no
		// caller comparison - any authenticated user could enumerate anyone's
		// attribute history (PII), and cross-tenant for admins (#400
		// precedent). Self-read passes; other targets need admin scope.
		if r.Header.Get("X-User-ID") != uid.String() && !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required to read another user's history")
			return
		}
		h.handleAttributeHistory(r.Context(), uid, w, r)
	})
	h.mux.HandleFunc("/api/v1/users/attestation/pending", h.handleAttestationPending)

	// User lifecycle automation
	h.mux.HandleFunc("/api/v1/users/lifecycle/rules", h.handleLifecycleRules)

	// Skill matrix
	h.mux.HandleFunc("/api/v1/users/skill-matrix", h.handleSkillMatrix)

	// Smart search
	h.mux.HandleFunc("/api/v1/users/smart-search", h.handleSmartSearch)

	// Provisioning webhooks
	h.mux.HandleFunc("/api/v1/users/provisioning-webhooks", h.handleProvisioningWebhooks)

	// IdP sync status
	h.mux.HandleFunc("/api/v1/identity/sync-status", h.handleSyncStatus)

	// Directory snapshot
	h.mux.HandleFunc("/api/v1/identity/directory-snapshot", h.handleDirectorySnapshot)

	// Search stats
	h.mux.HandleFunc("/api/v1/users/search-stats", h.handleSearchStats)

	// Directory health
	h.mux.HandleFunc("/api/v1/identity/directory-health", h.handleDirectoryHealth)

	// Directory reconcile
	h.mux.HandleFunc("/api/v1/identity/directory/reconcile", h.handleDirectoryReconcile)

	// Membership graph
	h.mux.HandleFunc("/api/v1/identity/groups", h.handleMembershipGraph)
	h.mux.HandleFunc("/api/v1/identity/groups/", h.handleMembershipGraph)
	h.mux.HandleFunc("/api/v1/identity/role-mining", h.handleRoleMining)
	h.mux.HandleFunc("/api/v1/identity/joiner-flow", h.handleJoinerFlow)
	h.mux.HandleFunc("/api/v1/identity/flows", h.handleJoinerFlow) // alias for frontend /api/v1/flows
	h.mux.HandleFunc("/api/v1/identity/access-review/campaigns", h.handleAccessReviewCampaigns)
	h.mux.HandleFunc("/api/v1/identity/saml/sp-health", h.handleSPHealth)
	h.mux.HandleFunc("/api/v1/identity/scim/sync-health", h.handleSCIMSyncHealth)
	h.mux.HandleFunc("/api/v1/identity/attribute-governance", h.handleAttributeGovernance)
	h.mux.HandleFunc("/api/v1/identity/entitlement-review/", h.handleEntitlementReview)
	h.mux.HandleFunc("/api/v1/identity/pipl/data-inventory", h.handlePIPLDataInventory)
	h.mux.HandleFunc("/api/v1/identity/pii/discover", h.handlePIIDiscover)
	h.mux.HandleFunc("/api/v1/identity/consent/registry", h.handleConsentRegistry)
	h.mux.HandleFunc("/api/v1/crypto/fields", h.handleCryptoFields)
	h.mux.HandleFunc("/api/v1/crypto/fields/", h.handleCryptoFields)
	// HR Connector Framework.
	h.mux.HandleFunc("/api/v1/hr/connectors", h.handleHRConnectors)
	h.mux.HandleFunc("/api/v1/hr/sync", h.handleHRSync)
	h.mux.HandleFunc("/api/v1/hr/sync/log", h.handleHRSyncLog)
	h.mux.HandleFunc("/api/v1/hr/dormant", h.handleHRDormant)
	h.mux.HandleFunc("/api/v1/hr/reconcile", h.handleHRReconcile)
	// RLS Administration.
	h.mux.HandleFunc("/api/v1/admin/rls/enable/", h.handleRLSEnable)
	h.mux.HandleFunc("/api/v1/admin/rls/status", h.handleRLSStatus)
	h.mux.HandleFunc("/api/v1/admin/rls/test", h.handleRLSTest)
	// SCIM outbound targets.
	h.mux.HandleFunc("/api/v1/scim/targets", h.handleSCIMTargets)
	h.mux.HandleFunc("/api/v1/scim/sync/log", h.handleSCIMSyncLog)
	h.mux.HandleFunc("/api/v1/scim/sync/", h.handleSCIMSyncTarget)
	// Self-service endpoints.
	// (#685 R64) self-service devices/sessions removed: gateway owns the
	// /api/v1/self-service prefix (routes to AUTH); this shadow copy trusted
	// bare X-User-ID headers on the direct mux (divergent auth model + data
	// source vs the JWT-self-authenticated AUTH implementation).
	h.mux.HandleFunc("/api/v1/self-service/privacy/delete-account", h.handleGDPRDeleteAccount)
	// Webhook CRUD.
	// (#686 R65) webhook CRUD shadow removed: gateway routes
	// /api/v1/webhooks to AUDIT (config.go:117) whose handler is full CRUD
	// on the same audit_webhooks table; this copy trusted a bare
	// X-Tenant-ID header on the direct mux (#685 shadow family).
	// Key rotation.
	h.mux.HandleFunc("/api/v1/admin/keys/rotate", h.handleKeyRotation)
	// Tenant Quota Engine.
	h.mux.HandleFunc("/api/v1/quotas/", h.handleTenantQuota)
	// Secrets Management (Vault/KMS/env).
	h.mux.HandleFunc("/api/v1/admin/secrets", h.handleSecretsList)
	h.mux.HandleFunc("/api/v1/admin/secrets/health", h.handleSecretsHealth)
	h.mux.HandleFunc("/api/v1/admin/secrets/rotate/", h.handleSecretsRotate)
	// Automated Backup System.
	h.mux.HandleFunc("/api/v1/admin/backups", h.handleBackupList)
	h.mux.HandleFunc("/api/v1/admin/backups/trigger", h.handleBackupTrigger)
	h.mux.HandleFunc("/api/v1/admin/backups/", h.handleBackupVerify)
	// MDM (Mobile Device Management).
	h.mux.HandleFunc("/api/v1/mdm/connectors", h.handleMDMConnectors)
	h.mux.HandleFunc("/api/v1/mdm/sync/", h.handleMDMSync)
	h.mux.HandleFunc("/api/v1/mdm/devices", h.handleMDMDevices)
	h.mux.HandleFunc("/api/v1/mdm/devices/", h.handleMDMCompliance)
	// WASM Plugin management.
	h.mux.HandleFunc("/api/v1/plugins", h.handlePluginsRoute)
	h.mux.HandleFunc("/api/v1/plugins/", h.handlePluginsRoute)
	// Notification Router.
	h.mux.HandleFunc("/api/v1/notifications/rules", h.handleNotificationRules)
	h.mux.HandleFunc("/api/v1/notifications/log", h.handleNotificationLog)
	h.mux.HandleFunc("/api/v1/identity/gdpr/export", h.handleGDPRExport)
	h.mux.HandleFunc("/api/v1/identity/scim/error-recovery", h.handleSCIMErrorRecovery)
	h.mux.HandleFunc("/api/v1/identity/idp/failover-config", h.handleIdPFailoverConfig)
	h.mux.HandleFunc("/api/v1/identity/groups/analytics", h.handleGroupAnalytics) // was /api/v1/identity/groups/ (duplicate)
	h.mux.HandleFunc("/api/v1/identity/provisioning/log", h.handleProvisioningLog)
	h.mux.HandleFunc("/api/v1/identity/user-lifecycle/stages", h.handleUserLifecycleStages)
	h.mux.HandleFunc("/api/v1/identity/saml/attribute-mapping", h.handleSAMLAttributeMapping)
	h.mux.HandleFunc("/api/v1/identity/scim/group-mapping", h.handleSCIMGroupMapping)
	h.mux.HandleFunc("/api/v1/identity/dashboard/stats", h.handleDashboardStats)
	h.mux.HandleFunc("/api/v1/identity/joiner-dashboard", h.handleJoinerDashboard)
	h.mux.HandleFunc("/api/v1/identity/scim/config", h.handleSCIMConfig)
	h.mux.HandleFunc("/api/v1/identity/scim/config/sync", h.handleSCIMConfigSync)
	h.mux.HandleFunc("/api/v1/identity/ldap/sync-config", h.handleLDAPSyncConfig)
	h.mux.HandleFunc("/api/v1/identity/ldap/sync-config/test", h.handleLDAPSyncConfigTest)
	h.mux.HandleFunc("/api/v1/identity/ldap/sync", h.handleLDAPSync)
	h.mux.HandleFunc("/api/v1/identity/ldap/sync-status", h.handleLDAPSyncStatus)
	h.mux.HandleFunc("/api/v1/identity/ldap/sync-history", h.handleLDAPSyncHistory)
	h.mux.HandleFunc("/api/v1/identity/idp/metadata-import", h.handleIdPMetadataImport)
	h.mux.HandleFunc("/api/v1/identity/branding/config", h.handleBrandingConfig)
	h.mux.HandleFunc("/api/v1/identity/user-lifecycle/config", h.handleUserLifecycleConfig)
	h.mux.HandleFunc("/api/v1/identity/scim/provisioning-config", h.handleSCIMProvisioningConfig)

	// SCIM token management API (admin JWT required).
	h.mux.HandleFunc("/api/v1/identity/scim/tokens", h.handleSCIMTokens)
	h.mux.HandleFunc("/api/v1/identity/scim/tokens/", h.handleSCIMTokens)

	// Zero-trust posture aggregation endpoint.
	h.mux.HandleFunc("/api/v1/zt/posture", h.handleZTPosture)

	// ReBAC tuple store + relation engine.
	h.mux.HandleFunc("/api/v1/identity/tuples", h.handleReBACTuples)
	h.mux.HandleFunc("/api/v1/identity/check", h.handleReBACCheck)

	// ReBAC ListObjects/ListSubjects.
	h.mux.HandleFunc("/api/v1/identity/list-objects", h.handleReBACListObjects)
	h.mux.HandleFunc("/api/v1/identity/list-subjects", h.handleReBACListSubjects)

	// ReBAC RBAC→tuple migration sync.
	h.mux.HandleFunc("/api/v1/identity/rebac/sync-rbac", h.handleReBACSyncRBAC)

	// JML identity lifecycle orchestration.
	h.mux.HandleFunc("/api/v1/identity/lifecycle/rules", h.handleJML)
	h.mux.HandleFunc("/api/v1/identity/lifecycle/events", h.handleJML)
	h.mux.HandleFunc("/api/v1/identity/lifecycle/executions", h.handleJML)
	h.mux.HandleFunc("/api/v1/identity/lifecycle/orchestrate", h.handleJMLOrchestrate)
	h.mux.HandleFunc("/api/v1/identity/lifecycle/orchestrate/", h.handleJMLOrchestrate)

	// Data governance + compliance engine.
	h.mux.HandleFunc("/api/v1/identity/data-governance/classifications", h.handleDataGovernance)
	h.mux.HandleFunc("/api/v1/identity/data-governance/dsr", h.handleDataGovernance)
	h.mux.HandleFunc("/api/v1/identity/data-governance/inventory", h.handleDataGovernance)

	// ZTNA Access Broker.
	h.mux.HandleFunc("/api/v1/ztna/apps", h.handleZTNA)
	h.mux.HandleFunc("/api/v1/ztna/apps/", h.handleZTNA)
	h.mux.HandleFunc("/api/v1/ztna/access-logs", h.handleZTNA)
	h.mux.HandleFunc("/api/v1/ztna/metrics", h.handleZTNA)
	h.mux.HandleFunc("/api/v1/ztna/test-policy", h.handleZTNA)

	// CIAM B2B self-registration + metrics + branding.
	h.mux.HandleFunc("/api/v1/identity/tenants/self-register", h.handleSelfRegister)
	h.mux.HandleFunc("/api/v1/identity/ciam/metrics", h.handleCIAMMetrics)
	h.mux.HandleFunc("/api/v1/identity/tenants/branding", h.handleTenantBranding)

	// Device posture + compliance evaluation.
	h.mux.HandleFunc("/api/v1/identity/devices/", h.handleDevicePosture)

	// Bulk user import (multi-hash, transparent re-hash).
	h.mux.HandleFunc("/api/v1/identity/users/bulk-import", h.handleBulkImport)
	h.mux.HandleFunc("/api/v1/users/bulk-import", h.handleBulkImport) // Console alias
	h.mux.HandleFunc("/api/v1/identity/users/import-async", h.handleImportAsyncList)
	h.mux.HandleFunc("/api/v1/identity/users/import-async/", h.handleImportAsyncStatus)
	h.mux.HandleFunc("/api/v1/identity/users/import-async/create", h.handleImportAsync)

	// Privilege creep detection.
	h.mux.HandleFunc("/api/v1/identity/privilege-creep", h.handlePrivilegeCreep)
	h.mux.HandleFunc("/api/v1/identity/privilege-creep/", h.handlePrivilegeCreep)
	h.mux.HandleFunc("/api/v1/policy/roles/", h.handlePrivilegeBaseline) // PUT /:id/baseline

	// Privileged operations audit log.
	h.mux.HandleFunc("/api/v1/identity/privileged-operations", h.handlePrivilegedOperations)

	// Automated access review scheduling.
	h.mux.HandleFunc("/api/v1/identity/review-schedules", h.handleReviewSchedules)
	h.mux.HandleFunc("/api/v1/identity/review-schedules/", h.handleReviewSchedules)

	// Identity orchestration journeys (JDL CRUD + dry-run).
	h.mux.HandleFunc("/api/v1/identity/journeys", h.handleJourneys)
	h.mux.HandleFunc("/api/v1/identity/journeys/", h.handleJourneys)

	// Federation Hub.
	h.mux.HandleFunc("/api/v1/identity/federation/entities", h.handleFederation)
	h.mux.HandleFunc("/api/v1/identity/federation/transform-rules", h.handleFederation)
	h.mux.HandleFunc("/api/v1/identity/federation/route-email", h.handleFederation)
	h.mux.HandleFunc("/api/v1/.well-known/federation-configuration", h.handleFederation)

	// F-34: Frontend-compatible federation endpoint aliases.
	h.mux.HandleFunc("/api/v1/identity/federation/discovery-rules", h.handleFederation)
	h.mux.HandleFunc("/api/v1/identity/federation/transforms", h.handleFederation)
	h.mux.HandleFunc("/api/v1/identity/federation/trust-relations", h.handleFederation)

	// JIT user provisioning.
	h.mux.HandleFunc("/api/v1/identity/jit/mappings", h.handleJIT)
	h.mux.HandleFunc("/api/v1/identity/jit/dry-run", h.jitDryRun)

	// SD-JWT selective disclosure.
	h.mux.HandleFunc("/api/v1/identity/sd-jwt/issue", h.handleSDJWTIssue)
	h.mux.HandleFunc("/api/v1/identity/sd-jwt/verify", h.handleSDJWTVerify)

	// Per-tenant rate limiting.
	h.mux.HandleFunc("/api/v1/identity/tenants/rate-limits", h.handleRateLimits)
	h.mux.HandleFunc("/api/v1/identity/tenants/rate-limits/", h.handleRateLimits)

	// Secret Broker (Zero-Trust).
	h.mux.HandleFunc("/api/v1/identity/secret-broker/targets", h.handleSecretBroker)
	h.mux.HandleFunc("/api/v1/identity/secret-broker/targets/", h.handleSecretBroker)
	h.mux.HandleFunc("/api/v1/identity/secret-broker/broker", h.handleSecretBroker)
	h.mux.HandleFunc("/api/v1/identity/secret-broker/active", h.handleSecretBroker)
	h.mux.HandleFunc("/api/v1/identity/secret-broker/revoke", h.handleSecretBroker)

	// DLP (Data Loss Prevention).
	h.mux.HandleFunc("/api/v1/identity/dlp/policies", h.handleDLP)
	h.mux.HandleFunc("/api/v1/identity/dlp/policies/", h.handleDLP)
	h.mux.HandleFunc("/api/v1/identity/dlp/events", h.handleDLP)
	h.mux.HandleFunc("/api/v1/identity/dlp/heatmap", h.handleDLP)
	h.mux.HandleFunc("/api/v1/identity/risk-scoring/config", h.handleIdentityRiskScoringConfig)
	h.mux.HandleFunc("/api/v1/identity/deprovisioning/config", h.handleDeprovisioningConfig)
	h.mux.HandleFunc("/api/v1/identity/account-linking/config", h.handleAccountLinkingConfig)
	h.mux.HandleFunc("/api/v1/identity/import-validation/config", h.handleImportValidationConfig)
	h.mux.HandleFunc("/api/v1/identity/nhi", h.handleNHIInventory)
	h.mux.HandleFunc("/api/v1/identity/nhi/orphans", h.handleNHIOrphans)
	h.mux.HandleFunc("/api/v1/identity/nhi/risk-alerts", h.handleNHIRisk)
	h.mux.HandleFunc("/api/v1/identity/nhi/risk/scan", h.handleNHIRisk)
	h.mux.HandleFunc("/api/v1/identity/nhi/", h.handleNHIDecommission)
	h.mux.HandleFunc("/api/v1/identity/vc/issue", h.handleVCIssue)
	h.mux.HandleFunc("/api/v1/identity/vc/verify", h.handleVCVerify)
	h.mux.HandleFunc("/api/v1/identity/vc/present", h.handleVCPresent)
	h.mux.HandleFunc("/api/v1/identity/vc", h.handleVCList)
	h.mux.HandleFunc("/api/v1/identity/vc/", h.handleVCRevoke)
	h.mux.HandleFunc("/api/v1/identity/did", func(w http.ResponseWriter, r *http.Request) {
		// (#106 R45) register/list on the registry are admin-only.
		if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
			writeJSONError(w, http.StatusForbidden, "admin scope required")
			return
		}
		if r.Method == http.MethodPost {
			h.handleDIDRegister(w, r)
		} else {
			h.handleDIDList(w, r)
		}
	})
	h.mux.HandleFunc("/api/v1/identity/did/", h.handleDIDRoute)

	// Org transfer
	h.mux.HandleFunc("/api/v1/users/transfer-org", h.handleTransferOrg)
	h.mux.HandleFunc("/api/v1/users/risk-profile", h.handleRiskProfile)
	h.mux.HandleFunc("/api/v1/users/consent-registry", h.handleConsentRegistry)
	h.mux.HandleFunc("/api/v1/users/aliases", h.handleUserAliases)
	h.mux.HandleFunc("/api/v1/users/reactivation-history", h.handleReactivationHistory)
	h.mux.HandleFunc("/api/v1/users/deprovision-schedule", h.handleDeprovisionSchedule)
	h.mux.HandleFunc("/api/v1/users/profile-diff", h.handleProfileDiff)

	// Settings routes (24 endpoints for admin console)
	h.registerSettingsRoutes()
}

// ServeHTTP implements http.Handler.
// SCIM token auth middleware wraps /scim/v2/ paths for bearer token verification.
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// (#326 R140) standard panic recovery from pkg/middleware: the old
	// hand-rolled recover logged only the panic value (no stack, no
	// method/path/request-id) and had no headersSent guard.
	ggidmw.PanicRecovery(ggidmw.RequestID(http.HandlerFunc(h.serve))).ServeHTTP(w, r)
}

func (h *HTTPHandler) serve(w http.ResponseWriter, r *http.Request) {
	// Inject tenant context from X-Tenant-ID header (same pattern as auth/audit).
	if tenantIDStr := r.Header.Get("X-Tenant-ID"); tenantIDStr != "" {
		if tenantID, err := uuid.Parse(tenantIDStr); err == nil {
			tc := &ggidtenant.Context{TenantID: tenantID, IsolationLevel: ggidtenant.IsolationShared}
			r = r.WithContext(ggidtenant.WithContext(r.Context(), tc))
		}
	}
	h.scimTokenAuth(h.mux).ServeHTTP(w, r)
}

func (h *HTTPHandler) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// readyz checks readiness for serving requests (readiness probe).
// Returns 503 if the database connection is unhealthy.
func (h *HTTPHandler) readyz(w http.ResponseWriter, r *http.Request) {
	if h.svc != nil {
		if pool := h.svc.Pool(); pool != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := pool.Ping(ctx); err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				json.NewEncoder(w).Encode(map[string]string{"status": "not ready", "error": "database unreachable"})
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
}

func (h *HTTPHandler) handleUsers(w http.ResponseWriter, r *http.Request) {
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	switch r.Method {
	case http.MethodPost:
		h.createUser(ctx, w, r)
	case http.MethodGet:
		h.listUsers(ctx, w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) handleUserByID(w http.ResponseWriter, r *http.Request) {
	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	// Extract user ID from path /api/v1/users/{id}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/users/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSONError(w, http.StatusBadRequest, "user ID is required")
		return
	}
	// (#53 batch-4 R234) /users/{id}/freeze|unfreeze delegate to the freeze
	// handler (the old literal /users/freeze registration could never carry
	// the {id} segment the parser expected).
	if len(parts) == 2 && (parts[1] == "freeze" || parts[1] == "unfreeze") {
		h.handleFreezeUnfreeze(w, r)
		return
	}

	// Handle /api/v1/users/me — current user profile.
	if parts[0] == "me" {
		if len(parts) > 1 && parts[1] == "permissions" {
			h.handleMePermissions(ctx, w, r)
			return
		}
		h.handleMe(ctx, w, r)
		return
	}

	userID, err := uuid.Parse(parts[0])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid user ID")
		return
	}

	// Check for sub-path (e.g. /api/v1/users/{id}/lock)
	action := ""
	if len(parts) > 1 && parts[1] != "" {
		action = parts[1]
	}

	// (#416 R215) in-service gate mirrors (#414 convention): the gateway
	// AdminOnlyPaths prefix "/api/v1/users" protects routed traffic, but
	// the bare mux trusts X-User-ID/X-Scopes headers on direct-to-identity
	// access (#410 family) - so the write arms enforce the same predicate
	// here. Admin-semantic operations (lifecycle, merge, attestation,
	// reassignment, template ops, delete/update) require an admin scope;
	// self-service user-scoped resources (avatar, timeline) also accept
	// the owner. Read arms (GET user/permissions/lifecycle-preview) stay
	// readable per the viewer-by-design RBAC matrix.
	isAdmin := sbHasAdminScope(r.Header.Get("X-Scopes"))
	isOwner := r.Header.Get("X-User-ID") == userID.String()
	adminOnlyWrite := (action == "" && (r.Method == http.MethodDelete ||
		r.Method == http.MethodPatch || r.Method == http.MethodPut)) ||
		action == "lock" || action == "unlock" || action == "deactivate" ||
		action == "activate" || action == "restore" || action == "merge" ||
		action == "attest" || action == "deprovision" || action == "reactivate" ||
		action == "reassign" || action == "clone-template" || action == "verify-email"
	if adminOnlyWrite && !isAdmin {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	if (action == "avatar" || action == "timeline" || action == "data-export") && !isAdmin && !isOwner {
		// (#814 R44) data-export joined avatar/timeline in the owner-or-admin
		// predicate: the GDPR Art.15 export dumps the target user's full PII
		// (email/phone/display_name/...) and previously had ZERO identity
		// checks - any tenant member hitting the bare mux could enumerate
		// UUIDs and pull everyone's export.
		writeJSONError(w, http.StatusForbidden, "owner or admin scope required")
		return
	}

	switch {
	case action == "" && r.Method == http.MethodGet:
		h.getUser(ctx, userID, w, r)
	case action == "" && r.Method == http.MethodDelete:
		h.deleteUser(ctx, userID, w, r)
	case action == "" && r.Method == http.MethodPatch:
		h.updateUser(ctx, userID, w, r)
	case action == "" && r.Method == http.MethodPut:
		h.updateUser(ctx, userID, w, r)
	case action == "lock" && r.Method == http.MethodPost:
		h.lockUser(ctx, userID, w, r)
	case action == "unlock" && r.Method == http.MethodPost:
		h.unlockUser(ctx, userID, w, r)
	case action == "deactivate" && r.Method == http.MethodPost:
		h.deactivateUser(ctx, userID, w, r)
	case action == "activate" && r.Method == http.MethodPost:
		h.activateUser(ctx, userID, w, r)
	case action == "verify-email" && r.Method == http.MethodPost:
		h.verifyUserEmail(ctx, userID, w, r)
	case action == "restore" && r.Method == http.MethodPost:
		h.restoreUser(ctx, userID, w, r)
	case action == "avatar" && r.Method == http.MethodPost:
		h.uploadAvatar(ctx, userID, w, r)
	case action == "merge" && r.Method == http.MethodPost:
		h.handleMerge(ctx, userID, w, r)
	case action == "lifecycle-preview" && r.Method == http.MethodGet:
		h.handleLifecyclePreview(ctx, userID, w, r)
	case action == "attest" && r.Method == http.MethodPost:
		h.handleAttest(ctx, userID, w, r)
	case action == "deprovision" && r.Method == http.MethodPost:
		h.handleDeprovision(ctx, userID, w, r)
	case action == "reactivate" && r.Method == http.MethodPost:
		h.reactivateUser(ctx, userID, w, r)
	case action == "data-export" && r.Method == http.MethodGet:
		h.dataExport(ctx, userID, w, r)
	case action == "timeline" && r.Method == http.MethodGet:
		h.handleUserTimeline(w, r)
	case action == "preferences":
		h.handleUserPreferences(ctx, userID, w, r)
	case action == "reassign" && r.Method == http.MethodPost:
		h.reassignUser(ctx, userID, w, r)
	case action == "permissions" && r.Method == http.MethodGet:
		// Return user's fine-grained permissions (union of all role permissions).
		// Used by auth service to populate JWT scopes at login time.
		h.handleUserPermissions(ctx, userID, w, r)
	case action == "login-context" && r.Method == http.MethodGet:
		// (#452 R244) combined user+roles+permissions read: collapses the
		// auth login path's three cross-service RTTs into one.
		h.handleUserLoginContext(ctx, userID, w, r)
	case action == "clone-template" && r.Method == http.MethodPost:
		h.handleCloneTemplate(ctx, userID, w, r)
	case action == "certification-status" && r.Method == http.MethodGet:
		h.handleCertificationStatus(ctx, userID, w, r)
	case action == "delegations":
		h.handleDelegations(ctx, userID, w, r)
	case action == "roles":
		h.handleUserRoles(ctx, userID, w, r)
	case action == "profile-completeness" && r.Method == http.MethodGet:
		h.handleProfileCompleteness(ctx, userID, w, r)
	case action == "management-chain" && r.Method == http.MethodGet:
		h.handleManagementChain(ctx, userID, w, r)
	case action == "credentials" || action == "sessions" || action == "scim" ||
		action == "social" || action == "impersonate" || action == "devices":
		// Return empty state for sub-resources not yet implemented as full endpoints.
		// Console expects 200 with empty array, not 405.
		writeJSON(w, http.StatusOK, map[string]any{action: []any{}})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleMe handles GET/POST /api/v1/users/me — current user profile.
// GET returns the user's full profile. POST updates limited fields.
// Uses X-User-ID header (set by Gateway after JWT verification) to identify the user.
func (h *HTTPHandler) handleMe(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "invalid user identity")
		return
	}

	switch r.Method {
	case http.MethodGet:
		user, err := h.svc.GetUser(ctx, userID)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, userToJSON(user))

	case http.MethodPost, http.MethodPatch:
		// Limited self-update: only display_name, phone, avatar_url.
		var body struct {
			DisplayName *string `json:"display_name"`
			Phone       *string `json:"phone"`
			AvatarURL   *string `json:"avatar_url"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB limit
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (#139 R57) self-update carried zero validation (createUser was
		// hardened in R327 but the UPDATE paths never got the treatment):
		// over-length phone/display_name surfaced as opaque 500s from the
		// VARCHAR overflow, and avatar_url accepted any scheme.
		if body.DisplayName != nil && len(*body.DisplayName) > 200 {
			writeJSONError(w, http.StatusBadRequest, "display_name too long (max 200)")
			return
		}
		if body.Phone != nil && len(*body.Phone) > 20 {
			writeJSONError(w, http.StatusBadRequest, "phone too long (max 20)")
			return
		}
		if body.AvatarURL != nil && *body.AvatarURL != "" {
			// (sa-144) empty string is the documented clear-avatar form and
			// stays allowed; any non-empty value must be an http(s) URL.
			if len(*body.AvatarURL) > 500 {
				writeJSONError(w, http.StatusBadRequest, "avatar_url too long (max 500)")
				return
			}
			if u, err := url.Parse(*body.AvatarURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				writeJSONError(w, http.StatusBadRequest, "avatar_url must be an http(s) URL")
				return
			}
		}
		user, err := h.svc.UpdateUser(ctx, userID, &domain.UpdateUserInput{
			DisplayName: body.DisplayName,
			Phone:       body.Phone,
			AvatarURL:   body.AvatarURL,
		})
		if err != nil {
			writeServiceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, userToJSON(user))

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPHandler) createUser(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	// (#448 R236 sa-99) the /api/v1/users collection route is a literal that
	// never reaches handleUserByID's adminOnlyWrite gate - a self-contained
	// admin check guards the real user-creating write (the caller supplies a
	// PERSISTENT password, unlike create-from-template's one-time one).
	if !sbHasAdminScope(r.Header.Get("X-Scopes")) {
		writeJSONError(w, http.StatusForbidden, "admin scope required")
		return
	}
	var req struct {
		Username    string `json:"username"`
		Email       string `json:"email"`
		Password    string `json:"password"`
		Phone       string `json:"phone"`
		DisplayName string `json:"display_name"`
		Locale      string `json:"locale"`
		Timezone    string `json:"timezone"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if req.Username == "" || req.Email == "" || req.Password == "" {
		writeJSONError(w, http.StatusBadRequest, "username, email, and password are required")
		return
	}

	// SECURITY: Enforce field length limits to prevent abuse.
	if len(req.Username) > 64 || len(req.Username) < 3 {
		writeJSONError(w, http.StatusBadRequest, "username must be 3-64 characters")
		return
	}
	if len(req.Email) > 320 {
		writeJSONError(w, http.StatusBadRequest, "email too long (max 320)")
		return
	}
	if len(req.DisplayName) > 128 {
		writeJSONError(w, http.StatusBadRequest, "display_name too long (max 128)")
		return
	}
	if len(req.Phone) > 20 {
		// (#159 R64) was 32 while users.phone is VARCHAR(20) - a 21-32
		// char phone passed validation then failed the INSERT with a 500.
		writeJSONError(w, http.StatusBadRequest, "phone too long (max 20)")
		return
	}
	if len(req.Locale) > 10 {
		// (#159 R64) users.locale is VARCHAR(10) - uncapped input hit pgx
		// overflow 500s on create.
		writeJSONError(w, http.StatusBadRequest, "locale too long (max 10)")
		return
	}
	if len(req.Timezone) > 50 {
		// (#159 R64) users.timezone is VARCHAR(50).
		writeJSONError(w, http.StatusBadRequest, "timezone too long (max 50)")
		return
	}

	// Email format validation
	if _, err := mail.ParseAddress(req.Email); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid email format")
		return
	}
	// (#346 R161) bare ParseAddress accepts invisible/homoglyph unicode
	// (U+00AD, Cyrillic) that renders pixel-identical to ASCII - near-duplicate
	// impersonation accounts pass byte-level lower() uniqueness. Reject
	// non-ASCII (mirrors the auth register boundary).
	for _, c := range req.Email {
		if c > 0x7F {
			writeJSONError(w, http.StatusBadRequest, "invalid email format")
			return
		}
	}

	// Password strength validation using tenant's password policy from DB
	var policyTenantID uuid.UUID
	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		policyTenantID = tc.TenantID
	}
	if pool := h.svc.Pool(); pool != nil && policyTenantID != (uuid.UUID{}) {
		// Try to load from DB; fall back to defaults matching auth service config
		minLen := 12
		requireUpper, requireLower, requireDigit, requireSpecial := true, true, true, false
		row := pool.QueryRow(ctx, `
			SELECT min_length, require_uppercase, require_lowercase, require_digit, require_special
			FROM password_policies WHERE tenant_id = $1 LIMIT 1`, policyTenantID)
		var dbMinLen int
		var dbUp, dbLow, dbDig, dbSpec bool
		if err := row.Scan(&dbMinLen, &dbUp, &dbLow, &dbDig, &dbSpec); err == nil && dbMinLen > 0 {
			minLen = dbMinLen
			requireUpper, requireLower, requireDigit, requireSpecial = dbUp, dbLow, dbDig, dbSpec
		}
		if len(req.Password) < minLen || len(req.Password) > 64 {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("password must be at least %d characters", minLen))
			return
		}
		hasUpper, hasLower, hasDigit, hasSpecial := false, false, false, false
		for _, c := range req.Password {
			switch {
			case c >= 'A' && c <= 'Z':
				hasUpper = true
			case c >= 'a' && c <= 'z':
				hasLower = true
			case c >= '0' && c <= '9':
				hasDigit = true
			case (c >= '!' && c <= '/') || (c >= ':' && c <= '@') || (c >= '[' && c <= '`') || (c >= '{' && c <= '~'):
				hasSpecial = true
			}
		}
		if requireUpper && !hasUpper {
			writeJSONError(w, http.StatusBadRequest, "password must contain at least one uppercase letter")
			return
		}
		if requireLower && !hasLower {
			writeJSONError(w, http.StatusBadRequest, "password must contain at least one lowercase letter")
			return
		}
		if requireDigit && !hasDigit {
			writeJSONError(w, http.StatusBadRequest, "password must contain at least one digit")
			return
		}
		if requireSpecial && !hasSpecial {
			writeJSONError(w, http.StatusBadRequest, "password must contain at least one special character")
			return
		}
	} else {
		// Fallback: basic validation if no DB pool
		if len(req.Password) < 8 || len(req.Password) > 64 {
			writeJSONError(w, http.StatusBadRequest, "password must be at least 8 characters")
			return
		}
	}

	// (#157 R64) quota enforcement / (#261 R106) atomic claim: the old
	// CheckQuota-then-create-then-increment sequence was check-then-act on
	// the denormalized tenant_usage counter - concurrent creates all passed
	// at remaining=1, and the post-response increment was best-effort (a
	// failure permanently undercounted). ClaimUsage reserves the unit in
	// ONE statement BEFORE the user is created; a create failure
	// compensates by releasing the claim.
	// (#270 R110) quota enforcement moved INTO IdentityService.CreateUser
	// (claim + compensation): the handler-level claim covered only this
	// REST path while SCIM single/bulk and CSV import bypassed it entirely;
	// keeping it here would double-claim. Refusal now surfaces as the
	// service's ErrResourceExhausted -> writeServiceError -> 429.
	user, err := h.svc.CreateUser(ctx, &domain.CreateUserInput{
		Username:    req.Username,
		Email:       req.Email,
		Password:    req.Password,
		Phone:       req.Phone,
		DisplayName: req.DisplayName,
		Locale:      req.Locale,
		Timezone:    req.Timezone,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, userToJSON(user))

	// Audit event: user created (#157 R64 - the usage table used to stay at
	// zero forever because nothing incremented it; the increment itself is
	// now the pre-create ClaimUsage from #261).
	if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.create", "success", "user", user.ID, tc.TenantID, actorID)
	}
}

func (h *HTTPHandler) getUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	m := userToJSON(user)
	// Enrich with roles (same as listUsers does); tenant-scoped when the
	// trusted header is present (#995 R71).
	userRolesMap := h.batchGetUserRoles(ctx, []*domain.User{user}, tenantFromHeader(r))
	if roles, ok := userRolesMap[user.ID]; ok {
		m["roles"] = roles
	} else {
		m["roles"] = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *HTTPHandler) listUsers(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	filter := &domain.ListUsersFilter{
		PageSize: 50,
		Offset:   0,
	}
	q := r.URL.Query()
	if s := q.Get("search"); s != "" {
		filter.Search = s
	}
	// Console uses ?q= alias for search
	if s := q.Get("q"); s != "" && filter.Search == "" {
		filter.Search = s
	}
	// (#133) exact-match params for machine callers: unique-index point
	// predicates instead of the ILIKE pattern that missed users beyond
	// page 1 in HTTPIdentityClient.GetUser fallback.
	if s := q.Get("username"); s != "" {
		filter.UsernameExact = s
	}
	if s := q.Get("email"); s != "" {
		filter.EmailExact = s
	}
	applyUsersListPaging(q, &filter.PageSize, &filter.Offset)

	// Multi-criteria filtering.
	if st := q.Get("status"); st != "" {
		ws := domain.UserStatus(st)
		if ws.IsValid() {
			filter.Status = &ws
		}
	}
	if ca := q.Get("created_after"); ca != "" {
		if t, err := time.Parse(time.RFC3339, ca); err == nil {
			filter.CreatedAfter = &t
		}
	}
	if cb := q.Get("created_before"); cb != "" {
		if t, err := time.Parse(time.RFC3339, cb); err == nil {
			filter.CreatedBefore = &t
		}
	}
	if la := q.Get("last_login_after"); la != "" {
		if t, err := time.Parse(time.RFC3339, la); err == nil {
			filter.LastLoginAfter = &t
		}
	}
	if oid := q.Get("org_id"); oid != "" {
		if id, err := uuid.Parse(oid); err == nil {
			filter.OrgID = &id
		}
	}
	if rid := q.Get("role_id"); rid != "" {
		if id, err := uuid.Parse(rid); err == nil {
			filter.RoleID = &id
		}
	}

	// Sorting.
	if sb := q.Get("sort_by"); sb != "" {
		filter.SortBy = sb
	}
	if so := q.Get("sort_order"); so == "desc" {
		filter.SortDesc = true
	} else if so == "asc" {
		filter.SortDesc = false
	}

	// Cache: only cache default list queries (no complex filters) for 30s.
	cacheKey := ""
	if filter.Search == "" && filter.Status == nil && filter.CreatedAfter == nil &&
		filter.CreatedBefore == nil && filter.LastLoginAfter == nil &&
		filter.OrgID == nil && filter.RoleID == nil &&
		// (#133 follow-up, sa-134) exact-match lookups must NOT share the
		// default-list cache key: different GetUser identifiers collided
		// on users:default:<tenant> and returned the wrong user within
		// the 30s TTL while poisoning the console's default list.
		filter.UsernameExact == "" && filter.EmailExact == "" &&
		filter.PageSize == 50 && filter.Offset == 0 &&
		// (R186 sa-123/sa-125) sort_by/sort_order were parsed but NOT
		// part of the guard: a sorted request cached its body under
		// users:default:<tenant> and every default-list reader in the
		// tenant got the sorted order (and page-1 window when total>50)
		// for the 30s TTL. Guard on the RAW query params, not the parsed
		// filter - sort_order=asc with empty sort_by must also skip.
		!q.Has("sort_by") && !q.Has("sort_order") {
		if tc, e := ggidtenant.FromContext(ctx); e == nil {
			cacheKey = "users:default:" + tc.TenantID.String()
			if cached, ok := globalTTLCache.Get(cacheKey); ok {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Cache", "HIT")
				w.Write(cached)
				return
			}
		}
	}

	result, err := h.svc.ListUsers(ctx, filter)
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Batch-fetch roles for all users in a single query to avoid N+1;
	// tenant-scoped when the trusted header is present (#995 R71).
	userRolesMap := h.batchGetUserRoles(ctx, result.Users, tenantFromHeader(r))

	users := make([]map[string]any, len(result.Users))
	for i, u := range result.Users {
		m := userToJSON(u)
		if roles, ok := userRolesMap[u.ID]; ok {
			m["roles"] = roles
		} else {
			m["roles"] = []map[string]any{}
		}
		users[i] = m
	}

	// Cache the response if caching is enabled. (R183 sa-112/sa-113) the
	// cached body used to omit has_more, so the SAME endpoint flipped
	// between a 4-key and 3-key envelope every 30s TTL cycle. Build ONE
	// body used by both the cache and the live write.
	respBody := map[string]any{
		"users":       users,
		"total":       result.Total,
		"next_offset": result.NextOffset,
		"has_more":    result.NextOffset > 0,
	}
	if cacheKey != "" {
		if data, err := json.Marshal(respBody); err == nil {
			globalTTLCache.Set(cacheKey, data, 30*time.Second)
		}
	}

	writeJSON(w, http.StatusOK, respBody)
}

func (h *HTTPHandler) deleteUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteUser(ctx, userID); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)

	// Invalidate user list cache.
	globalTTLCache.Invalidate("users:default:")

	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.delete", "success", "user", userID, tc.TenantID, actorID)
	}
}

func (h *HTTPHandler) updateUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	var req struct {
		Phone       *string `json:"phone"`
		DisplayName *string `json:"display_name"`
		Locale      *string `json:"locale"`
		Timezone    *string `json:"timezone"`
		Status      *string `json:"status"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB limit
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// (#139 R57) admin update shared the length gap (avatar scheme is
	// /me-only; this path has no avatar_url field). DB ceiling is 20/200.
	if req.Phone != nil && len(*req.Phone) > 20 {
		writeJSONError(w, http.StatusBadRequest, "phone too long (max 20)")
		return
	}
	if req.DisplayName != nil && len(*req.DisplayName) > 200 {
		writeJSONError(w, http.StatusBadRequest, "display_name too long (max 200)")
		return
	}
	// (#159 R64) locale/timezone used to pass through uncapped on update
	// while phone/display_name above were capped - VARCHAR(10)/50 overflow.
	if req.Locale != nil && len(*req.Locale) > 10 {
		writeJSONError(w, http.StatusBadRequest, "locale too long (max 10)")
		return
	}
	if req.Timezone != nil && len(*req.Timezone) > 50 {
		writeJSONError(w, http.StatusBadRequest, "timezone too long (max 50)")
		return
	}

	// Handle status change via dedicated endpoints.
	if req.Status != nil {
		statusStr := *req.Status
		// Map common API aliases to DB-accepted values.
		switch statusStr {
		case "suspended":
			statusStr = "locked" // "suspended" in UI = "locked" in DB
		case "inactive":
			statusStr = "disabled"
		}

		validStatuses := map[string]bool{"active": true, "locked": true, "disabled": true, "deleted": true}
		if !validStatuses[statusStr] {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid status: %s (accepted: active, locked, disabled, suspended)", *req.Status))
			return
		}

		userStatus := domain.UserStatus(statusStr)
		user, err := h.svc.SetUserStatus(ctx, userID, userStatus)
		if err != nil {
			writeServiceError(w, err)
			return
		}
		if tc, e := ggidtenant.FromContext(ctx); e == nil {
			actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
			h.publishAuditEvent("user.status_change", "success", "user", userID, tc.TenantID, actorID)
		}
		writeJSON(w, http.StatusOK, userToJSON(user))
		return
	}

	user, err := h.svc.UpdateUser(ctx, userID, &domain.UpdateUserInput{
		Phone:       req.Phone,
		DisplayName: req.DisplayName,
		Locale:      req.Locale,
		Timezone:    req.Timezone,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.update", "success", "user", userID, tc.TenantID, actorID)
	}
	// (#147 R59) updateUser previously never invalidated the cached
	// users:default list (only deleteUser did) - stale display data
	// for up to 30s after an admin profile edit.
	globalTTLCache.Invalidate("users:default:")
	writeJSON(w, http.StatusOK, userToJSON(user))
}

func (h *HTTPHandler) lockUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	user, err := h.svc.LockUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// (#574 E4 R327) status changes must invalidate the user list cache
	// (updateUser :1209 / deleteUser :1119 convention, #147 R59).
	globalTTLCache.Invalidate("users:default:")
	writeJSON(w, http.StatusOK, userToJSON(user))

	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.lock", "success", "user", userID, tc.TenantID, actorID)
	}
}

func (h *HTTPHandler) unlockUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	user, err := h.svc.UnlockUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// (#574 E4 R327) status changes must invalidate the user list cache
	// (updateUser :1209 / deleteUser :1119 convention, #147 R59).
	globalTTLCache.Invalidate("users:default:")
	writeJSON(w, http.StatusOK, userToJSON(user))

	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.unlock", "success", "user", userID, tc.TenantID, actorID)
	}
}

func (h *HTTPHandler) deactivateUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	user, err := h.svc.DeactivateUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// (#574 E4 R327) status changes must invalidate the user list cache
	// (updateUser :1209 / deleteUser :1119 convention, #147 R59).
	globalTTLCache.Invalidate("users:default:")
	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.deactivate", "success", "user", userID, tc.TenantID, actorID)
	}
	writeJSON(w, http.StatusOK, userToJSON(user))
}

func (h *HTTPHandler) activateUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	user, err := h.svc.ActivateUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	// (#574 E4 R327) status changes must invalidate the user list cache
	// (updateUser :1209 / deleteUser :1119 convention, #147 R59).
	globalTTLCache.Invalidate("users:default:")
	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.activate", "success", "user", userID, tc.TenantID, actorID)
	}
	writeJSON(w, http.StatusOK, userToJSON(user))
}

// verifyUserEmail handles POST /api/v1/users/{id}/verify-email. It records
// an email as verified on the caller's word, so it is an admin operation
// (handleUserByID's gate): the auth service exercises it with service
// authority after a user opens a verification link it issued. The body may
// name the address that was proven; it then has to be one of the user's.
func (h *HTTPHandler) verifyUserEmail(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if r.ContentLength != 0 {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	user, err := h.svc.MarkEmailVerified(ctx, userID, body.Email)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	globalTTLCache.Invalidate("users:default:")
	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.verify_email", "success", "user", userID, tc.TenantID, actorID)
	}
	writeJSON(w, http.StatusOK, userToJSON(user))
}

func (h *HTTPHandler) restoreUser(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	user, err := h.svc.RestoreUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if tc, e := ggidtenant.FromContext(ctx); e == nil {
		actorID, _ := uuid.Parse(r.Header.Get("X-User-ID"))
		h.publishAuditEvent("user.restore", "success", "user", userID, tc.TenantID, actorID)
	}
	writeJSON(w, http.StatusOK, userToJSON(user))
}

// uploadAvatar handles POST /api/v1/users/{id}/avatar.
// Accepts multipart/form-data with an image file (max 2MB, image/* types).
// Stores the file locally and returns the avatar_url.
func (h *HTTPHandler) uploadAvatar(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	// Limit request body to 2MB.
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20) // 2MB

	if err := r.ParseMultipartForm(2 << 20); err != nil {
		writeJSONError(w, http.StatusBadRequest, "file too large or invalid form data (max 2MB)")
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close()

	// Validate content type.
	contentType := header.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "image/") {
		writeJSONError(w, http.StatusBadRequest, "file must be an image (image/*)")
		return
	}

	// Validate file size (redundant with MaxBytesReader, but explicit).
	if header.Size > 2<<20 {
		writeJSONError(w, http.StatusBadRequest, "file size exceeds 2MB limit")
		return
	}

	// Read the file content.
	data, err := io.ReadAll(file)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to read file")
		return
	}

	// SECURITY: Validate magic bytes via http.DetectContentType.
	// The Content-Type header is client-controlled and can be spoofed.
	// DetectContentType reads the first 512 bytes to determine the real type.
	detected := http.DetectContentType(data)
	if !strings.HasPrefix(detected, "image/") {
		writeJSONError(w, http.StatusBadRequest, "file content is not a valid image")
		return
	}
	// Update contentType to the detected value for extension mapping.
	contentType = detected

	// Determine file extension from content type.
	ext := ".png"
	switch contentType {
	case "image/jpeg", "image/jpg":
		ext = ".jpg"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	}

	// Store file locally (production would use S3/CDN).
	avatarDir := "uploads/avatars"
	if err := os.MkdirAll(avatarDir, 0755); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create avatar directory")
		return
	}

	filename := userID.String() + ext
	filePath := filepath.Join(avatarDir, filename)

	if err := os.WriteFile(filePath, data, 0644); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to save avatar")
		return
	}

	// Update user's avatar_url in the database.
	avatarURL := "/uploads/avatars/" + filename
	_, err = h.svc.UpdateUser(ctx, userID, &domain.UpdateUserInput{
		AvatarURL: &avatarURL,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"status":     "uploaded",
		"avatar_url": avatarURL,
	})
}

// --- Helpers ---

func injectTenant(r *http.Request) (context.Context, bool) {
	// Security (P0 BOLA fix): prefer tenant context already set by auth middleware.
	// This prevents cross-tenant access via X-Tenant-ID header manipulation.
	if existingTC, err := ggidtenant.FromContext(r.Context()); err == nil && existingTC.TenantID != uuid.Nil {
		return r.Context(), true
	}
	// Fallback to X-Tenant-ID header.
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		return nil, false
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		return nil, false
	}
	tc := &ggidtenant.Context{
		TenantID:       tenantID,
		IsolationLevel: ggidtenant.IsolationShared,
	}
	return ggidtenant.WithContext(r.Context(), tc), true
}

func userToJSON(u *domain.User) map[string]any {
	m := map[string]any{
		"id":             u.ID.String(),
		"tenant_id":      u.TenantID.String(),
		"username":       u.Username,
		"email":          u.Email,
		"phone":          u.Phone,
		"status":         string(u.Status),
		"email_verified": u.EmailVerified,
		"display_name":   u.DisplayName,
		"locale":         u.Locale,
		"timezone":       u.Timezone,
		"created_at":     u.CreatedAt,
		"updated_at":     u.UpdatedAt,
	}
	if u.PrimaryEmailID != nil {
		m["primary_email_id"] = u.PrimaryEmailID.String()
	}
	return m
}

// batchGetUserRoles fetches roles for all given users in a single query,
// returning a map of user_id → list of role info. Returns empty map on error.
// tenantFromHeader resolves the gateway-trusted X-Tenant-ID header to a
// UUID, returning uuid.Nil when absent/unparseable (callers then fall back
// to the unfiltered legacy shape - display-only paths).
func tenantFromHeader(r *http.Request) uuid.UUID {
	if v := r.Header.Get("X-Tenant-ID"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			return id
		}
	}
	return uuid.Nil
}

// userRolesBatchQuery (#995 R71) builds the user_roles batch lookup.
// When tenantID is non-Nil the roles join is tenant-scoped, aligning this
// read with queryUserPermissions (same handler, r.tenant_id = $2) and the
// oauth fetchUserRolesAndKeys join - previously the login-context leg fed
// the auth roles claim with the CROSS-TENANT union of a user's role rows,
// so a user holding roles in tenant B minted a tenant-A social token whose
// roles claim leaked tenant-B role names into tenant-A dynamic RBAC
// matching (rbac_dynamic matches names/keys tenant-independently by
// design). Nil tenant keeps the legacy unfiltered shape for callers with
// no tenant context (display enrichment only).
func userRolesBatchQuery(userIDs []uuid.UUID, tenantID uuid.UUID) (string, []any) {
	sqlStr := `
		SELECT ur.user_id, ur.role_id::text, COALESCE(r.name, r.key, ur.role_id::text), ur.created_at
		FROM user_roles ur
		LEFT JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = ANY($1)`
	args := []any{userIDs}
	if tenantID != uuid.Nil {
		sqlStr += `
		AND r.tenant_id = $2`
		args = append(args, tenantID)
	}
	sqlStr += `
		ORDER BY ur.created_at DESC`
	return sqlStr, args
}

func (h *HTTPHandler) batchGetUserRoles(ctx context.Context, users []*domain.User, tenantID uuid.UUID) map[uuid.UUID][]map[string]any {
	result := make(map[uuid.UUID][]map[string]any)
	pool := h.svc.Pool()
	if pool == nil || len(users) == 0 {
		return result
	}

	// Collect user IDs.
	userIDs := make([]uuid.UUID, len(users))
	for i, u := range users {
		userIDs[i] = u.ID
	}

	sqlStr, args := userRolesBatchQuery(userIDs, tenantID)
	rows, err := pool.Query(ctx, sqlStr, args...)
	if err != nil {
		return result
	}
	defer rows.Close()

	for rows.Next() {
		var userID uuid.UUID
		var roleID, roleName string
		var assignedAt time.Time
		if err := rows.Scan(&userID, &roleID, &roleName, &assignedAt); err != nil {
			continue
		}
		result[userID] = append(result[userID], map[string]any{
			"role_id":     roleID,
			"role_name":   roleName,
			"assigned_at": assignedAt,
		})
	}
	if err := rows.Err(); err != nil { // (#172 R71) batch helper returns partial map; log the iteration failure
		slog.Warn("batchGetUserRoles: rows iteration error", "error", err)
	}
	return result
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	httputil.WriteJSON(w, status, data)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	ggiderrors.WriteSimpleAPIError(w, status, httpStatusToCode(status), msg)
}

// httpStatusToCode maps an HTTP status code to a GGID error code string.
func httpStatusToCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return string(ggiderrors.ErrInvalidArgument)
	case http.StatusUnauthorized:
		return string(ggiderrors.ErrUnauthenticated)
	case http.StatusForbidden:
		return string(ggiderrors.ErrPermissionDenied)
	case http.StatusNotFound:
		return string(ggiderrors.ErrNotFound)
	case http.StatusConflict:
		return string(ggiderrors.ErrAlreadyExists)
	case http.StatusTooManyRequests:
		return string(ggiderrors.ErrResourceExhausted)
	default:
		return string(ggiderrors.ErrInternal)
	}
}

func writeServiceError(w http.ResponseWriter, err error) {
	ggiderrors.WriteAPIError(w, err, "")
}

// handleImportCSV handles POST /api/v1/users/import
// Accepts CSV body with columns: username,email,password
func (h *HTTPHandler) handleImportCSV(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10<<20)) // 10MB limit
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer r.Body.Close()

	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty CSV")
		return
	}
	// (#273 R111) row cap: each row runs Argon2id (~30-60ms CPU) serially
	// in this one request goroutine - a 10MB body of ~35-byte rows was
	// 100k+ rows = 1-4 CPU-hours per request, starving logins (same
	// Argon2id pool) on the shared service. Larger imports must use the
	// async path (/api/v1/identity/users/import-async).
	if len(lines) > 2000 {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "CSV exceeds 2000 rows; use the async import endpoint (/api/v1/identity/users/import-async)")
		return
	}

	// Skip header row if it looks like a header.
	startIdx := 0
	if strings.Contains(strings.ToLower(lines[0]), "username") {
		startIdx = 1
	}

	type importResult struct {
		Line    int    `json:"line"`
		Status  string `json:"status"`
		Message string `json:"message,omitempty"`
	}

	var results []importResult
	successCount := 0

	for i := startIdx; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}

		fields := strings.Split(line, ",")
		if len(fields) < 3 {
			results = append(results, importResult{Line: i + 1, Status: "error", Message: "need username,email,password"})
			continue
		}

		username := strings.TrimSpace(fields[0])
		email := strings.TrimSpace(fields[1])
		password := strings.TrimSpace(fields[2])

		if username == "" || email == "" || password == "" {
			results = append(results, importResult{Line: i + 1, Status: "error", Message: "empty fields"})
			continue
		}

		// Email format validation.
		if _, err := mail.ParseAddress(email); err != nil {
			results = append(results, importResult{Line: i + 1, Status: "error", Message: "invalid email format"})
			continue
		}

		// Password strength check (min 8 chars, must have upper+lower+digit).
		if len(password) < 8 || len(password) > 64 {
			results = append(results, importResult{Line: i + 1, Status: "error", Message: "password must be at least 8 characters"})
			continue
		}
		var hasUpper, hasLower, hasDigit bool
		for _, ch := range password {
			switch {
			case 'A' <= ch && ch <= 'Z':
				hasUpper = true
			case 'a' <= ch && ch <= 'z':
				hasLower = true
			case '0' <= ch && ch <= '9':
				hasDigit = true
			}
		}
		if !hasUpper || !hasLower || !hasDigit {
			results = append(results, importResult{Line: i + 1, Status: "error", Message: "password must contain uppercase, lowercase, and digit"})
			continue
		}

		_, err := h.svc.CreateUser(r.Context(), &domain.CreateUserInput{
			Username: username,
			Email:    email,
			Password: password,
		})
		if err != nil {
			results = append(results, importResult{Line: i + 1, Status: "error", Message: "user creation failed"})
			continue
		}

		results = append(results, importResult{Line: i + 1, Status: "created"})
		successCount++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total":   len(lines) - startIdx,
		"success": successCount,
		"failed":  len(lines) - startIdx - successCount,
		"results": results,
	})
}

// handleExportUsers handles GET /api/v1/users/export?format=csv|json
// Streams the user list in the requested format.
func (h *HTTPHandler) handleExportUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	ctx, ok := injectTenant(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "missing or invalid X-Tenant-ID header")
		return
	}

	format := r.URL.Query().Get("format")
	if format == "" {
		format = "csv"
	}
	if format != "csv" && format != "json" {
		writeJSONError(w, http.StatusBadRequest, "format must be csv or json")
		return
	}

	if h.svc == nil {
		writeJSONError(w, http.StatusInternalServerError, "service not initialized")
		return
	}

	// (#184 R72) the single 10000-page request was clamped by pg_repo's
	// >100 guard to the DEFAULT 20 - silently exporting only the 20 newest
	// users. Page through at the repo cap until NextOffset is empty.
	// (#827 R48) the export previously buffered EVERY page into one slice
	// (100k users = 30-60MB, doubled transiently for the json map build)
	// before writing anything. Stream per page instead: constant memory,
	// partial results still hit the client early.
	// (#827 R40) OFFSET paging replaced by a keyset cursor: each page
	// starts strictly after the previous page's last (created_at, id) -
	// a constant index seek per page instead of O(offset) skipped rows
	// (1e5 users was ~50M cumulative row visits), and deep pages no
	// longer shift under concurrent writes. See pg_repo ListUsers.
	const exportPageSize = 100  // pg_repo's hard cap per call
	const exportHardLimit = 1e5 // bound time for very large tenants
	total := 0

	// keyset cursor state; nil cursor = first page from the top.
	curCreatedAt, curID := (*time.Time)(nil), uuid.UUID{}

	switch format {
	case "csv":
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="users_export.csv"`)
		wr := csv.NewWriter(w)
		wr.Write([]string{"id", "username", "email", "phone", "status", "display_name", "created_at"})
		sanitize := func(s string) string {
			trimmed := strings.TrimLeft(s, " \t\r\n\x00")
			if len(trimmed) > 0 && (trimmed[0] == '=' || trimmed[0] == '+' || trimmed[0] == '-' || trimmed[0] == '@') {
				return "'" + s
			}
			return s
		}
		for {
			result, err := h.svc.ListUsers(ctx, &domain.ListUsersFilter{
				PageSize:        exportPageSize,
				CursorCreatedAt: curCreatedAt,
				CursorID:        curID,
			})
			if err != nil {
				writeServiceError(w, err)
				return
			}
			if result == nil {
				break
			}
			for _, u := range result.Users {
				wr.Write([]string{
					u.ID.String(),
					sanitize(u.Username),
					sanitize(u.Email),
					sanitize(u.Phone),
					string(u.Status),
					sanitize(u.DisplayName),
					u.CreatedAt.Format(time.RFC3339),
				})
			}
			if n := len(result.Users); n > 0 {
				last := result.Users[n-1]
				curCreatedAt, curID = &last.CreatedAt, last.ID
			}
			wr.Flush()
			total += len(result.Users)
			if result.NextOffset == 0 || total >= exportHardLimit {
				break
			}
		}
	case "json":
		// SECURITY: Map to safe fields only — never serialize raw User struct
		// (would leak PasswordHash, LastLoginIP, DeletedAt, ExternalID).
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="users_export.json"`)
		io.WriteString(w, `{"users":[`)
		first := true
		for {
			result, err := h.svc.ListUsers(ctx, &domain.ListUsersFilter{
				PageSize:        exportPageSize,
				CursorCreatedAt: curCreatedAt,
				CursorID:        curID,
			})
			if err != nil {
				writeServiceError(w, err)
				return
			}
			if result == nil {
				break
			}
			for _, u := range result.Users {
				safe := map[string]any{
					"id":           u.ID.String(),
					"tenant_id":    u.TenantID.String(),
					"username":     u.Username,
					"email":        u.Email,
					"display_name": u.DisplayName,
					"status":       string(u.Status),
					"created_at":   u.CreatedAt.Format(time.RFC3339),
					"updated_at":   u.UpdatedAt.Format(time.RFC3339),
				}
				b, _ := json.Marshal(safe)
				if !first {
					io.WriteString(w, ",")
				}
				first = false
				w.Write(b)
			}
			if n := len(result.Users); n > 0 {
				last := result.Users[n-1]
				curCreatedAt, curID = &last.CreatedAt, last.ID
			}
			total += len(result.Users)
			if result.NextOffset == 0 || total >= exportHardLimit {
				break
			}
		}
		io.WriteString(w, `]}`)
	default:
		writeJSONError(w, http.StatusBadRequest, "unsupported format")
	}
}

// writeJSONError writes a standard JSON error response.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	ggiderrors.WriteSimpleAPIError(w, status, httpStatusToCode(status), msg)
}

// handleMePermissions returns the merged permissions for the current user
// (union of all assigned roles' permissions).
// GET /api/v1/users/me/permissions
func (h *HTTPHandler) handleMePermissions(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"permissions": []any{}})
		return
	}

	// Query union of all role permissions for this user.
	// PM created role_permissions + permissions tables.
	tenantID := r.Header.Get("X-Tenant-ID")
	rows, err := pool.Query(ctx, `
			SELECT DISTINCT p.key, p.resource_type, p.action,
			       COALESCE(p.description, '')
			FROM role_permissions rp
			JOIN permissions p ON p.id = rp.permission_id
			JOIN user_roles ur ON ur.role_id = rp.role_id
			JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = $1 AND r.tenant_id = $2
			ORDER BY p.resource_type, p.action
		`, userIDStr, tenantID)
	if err != nil {
		// Fallback: try role_route_permissions table (alternative schema)
		rows2, err2 := pool.Query(ctx, `
			SELECT rrp.route_prefix, rrp.permission_level
			FROM role_route_permissions rrp
			JOIN user_roles ur ON ur.role_id = rrp.role_id
			JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = $1 AND r.tenant_id = $2
			ORDER BY rrp.route_prefix
		`, userIDStr, tenantID)
		if err2 != nil {
			// (#853 R58, #852 twin) both the primary and the fallback query
			// failed - an empty 200 here silently erases the caller's
			// permission view. Keep the degrade, log it (#307 pattern).
			slog.Error("me permissions PG read failed (primary + fallback) - degrading to empty permissions", "error", err, "fallback_error", err2, "user_id", userIDStr, "source", "pg-degraded")
			writeJSON(w, http.StatusOK, map[string]any{"permissions": []any{}})
			return
		}
		defer rows2.Close()

		type routePerm struct {
			Route string `json:"route"`
			Level string `json:"level"`
		}
		perms := []routePerm{}
		for rows2.Next() {
			var p routePerm
			if err := rows2.Scan(&p.Route, &p.Level); err != nil {
				// (#853 R58) dropped rows silently narrow the permission view.
				slog.Error("me permissions fallback row scan failed - permission omitted", "error", err, "user_id", userIDStr)
				continue
			}
			perms = append(perms, p)
		}
		writeJSON(w, http.StatusOK, map[string]any{"permissions": perms, "total": len(perms)})
		return
	}
	defer rows.Close()

	type apiPerm struct {
		Key          string `json:"key"`
		ResourceType string `json:"resource_type"`
		Action       string `json:"action"`
		Description  string `json:"description"`
	}
	perms := []apiPerm{}
	for rows.Next() {
		var p apiPerm
		if err := rows.Scan(&p.Key, &p.ResourceType, &p.Action, &p.Description); err != nil {
			// (#853 R58) dropped rows silently narrow the permission view.
			slog.Error("me permissions row scan failed - permission omitted", "error", err, "user_id", userIDStr)
			continue
		}
		perms = append(perms, p)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		writeJSONError(w, http.StatusInternalServerError, "failed to list permissions")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"permissions": perms, "total": len(perms)})
}

// userPermRow is one fine-grained permission for the login-context /
// permissions read arms (key is what auth consumes into JWT claims).
type userPermRow struct {
	Key          string `json:"key"`
	ResourceType string `json:"resource_type"`
	Action       string `json:"action"`
	Description  string `json:"description"`
}

// queryUserPermissions is the shared permissions-union SQL behind
// handleUserPermissions and handleUserLoginContext (#452 R244): one code
// path, no shape drift between the two arms.
func (h *HTTPHandler) queryUserPermissions(ctx context.Context, userID uuid.UUID, tenantID string) []userPermRow {
	pool := h.svc.Pool()
	if pool == nil {
		return []userPermRow{}
	}
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT p.key, p.resource_type, p.action, COALESCE(p.description, '')
		FROM role_permissions rp
		JOIN permissions p ON p.id = rp.permission_id
		JOIN user_roles ur ON ur.role_id = rp.role_id
		JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = $1 AND r.tenant_id = $2
		ORDER BY p.resource_type, p.action
	`, userID, tenantID)
	if err != nil {
		// (#867 R67) silent empty permissions fed the JWT permissions claim
		// with zero trace. Fail closed (empty) but LOUD.
		slog.Error("queryUserPermissions: query failed - returning empty permissions (fail-closed)", "error", err, "user_id", userID)
		return []userPermRow{}
	}
	defer rows.Close()
	perms := []userPermRow{}
	for rows.Next() {
		var p userPermRow
		if err := rows.Scan(&p.Key, &p.ResourceType, &p.Action, &p.Description); err != nil {
			slog.Error("queryUserPermissions: scan failed - returning empty permissions (fail-closed)", "error", err, "user_id", userID)
			return []userPermRow{}
		}
		perms = append(perms, p)
	}
	if err := rows.Err(); err != nil {
		// (#867 R67) truncated reads used to pose as the full permission set.
		slog.Error("queryUserPermissions: iteration failed - returning empty permissions (fail-closed)", "error", err, "user_id", userID)
		return []userPermRow{}
	}
	return perms
}

// handleUserLoginContext (#452 R244): GET /api/v1/users/{id}/login-context
// returns the login path's user+roles+permissions in one response - the
// auth service's 3 serial RTTs become 1. Same pieces as getUser +
// handleUserPermissions, zero new SQL shapes.
func (h *HTTPHandler) handleUserLoginContext(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	user, err := h.svc.GetUser(ctx, userID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	m := userToJSON(user)
	// (#995 R71) login-context feeds the auth roles claim: the batch MUST be
	// tenant-scoped with the same trusted header source as the permissions
	// leg below - the cross-tenant union leaked foreign role names into the
	// minted JWT roles claim.
	userRolesMap := h.batchGetUserRoles(ctx, []*domain.User{user}, tenantFromHeader(r))
	if roles, ok := userRolesMap[user.ID]; ok {
		m["roles"] = roles
	} else {
		m["roles"] = []map[string]any{}
	}
	perms := h.queryUserPermissions(ctx, userID, r.Header.Get("X-Tenant-ID"))
	m["permissions"] = perms
	writeJSON(w, http.StatusOK, m)
}

// handleUserPermissions returns the fine-grained permissions for a specific user ID.
// GET /api/v1/users/{id}/permissions
// Used by auth service to populate JWT scopes (inventory:read, orders:write, etc.)
func (h *HTTPHandler) handleUserPermissions(ctx context.Context, userID uuid.UUID, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	pool := h.svc.Pool()
	if pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{"permissions": []any{}})
		return
	}

	tenantID := r.Header.Get("X-Tenant-ID")
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT p.key, p.resource_type, p.action, COALESCE(p.description, '')
		FROM role_permissions rp
		JOIN permissions p ON p.id = rp.permission_id
		JOIN user_roles ur ON ur.role_id = rp.role_id
		JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = $1 AND r.tenant_id = $2
		ORDER BY p.resource_type, p.action
	`, userID, tenantID)
	if err != nil {
		// (#852 R58) this endpoint feeds the auth service's JWT scope
		// population - an empty 200 here silently shrinks issued tokens.
		// Keep the degrade (fail-closed would break the login chain) but it
		// must leave an Error record behind (#307 pattern).
		slog.Error("user permissions PG read failed - degrading to empty permissions (JWT scopes will shrink)", "error", err, "user_id", userID, "source", "pg-degraded")
		writeJSON(w, http.StatusOK, map[string]any{"permissions": []any{}})
		return
	}
	defer rows.Close()

	type apiPerm struct {
		Key          string `json:"key"`
		ResourceType string `json:"resource_type"`
		Action       string `json:"action"`
		Description  string `json:"description"`
	}
	perms := []apiPerm{}
	for rows.Next() {
		var p apiPerm
		if err := rows.Scan(&p.Key, &p.ResourceType, &p.Action, &p.Description); err != nil {
			// (#852 R58) a dropped permission row silently narrows the JWT
			// scopes derived from this response - log it loudly.
			slog.Error("user permissions row scan failed - permission omitted from response", "error", err, "user_id", userID)
			continue
		}
		perms = append(perms, p)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		writeJSONError(w, http.StatusInternalServerError, "failed to list permissions")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"permissions": perms, "total": len(perms)})
}

// handleMePermissionsWrapper adapts the internal handler to http.HandlerFunc.
func (h *HTTPHandler) handleMePermissionsWrapper(w http.ResponseWriter, r *http.Request) {
	h.handleMePermissions(r.Context(), w, r)
}

// handleMeWrapper adapts the internal handler to http.HandlerFunc.
func (h *HTTPHandler) handleMeWrapper(w http.ResponseWriter, r *http.Request) {
	h.handleMe(r.Context(), w, r)
}
