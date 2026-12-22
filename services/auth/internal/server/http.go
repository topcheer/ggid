// Package server implements the HTTP server for the Auth Service.
package server

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"

	"github.com/ggid/ggid/pkg/audit"
	"github.com/ggid/ggid/pkg/crypto"
	ggiderrors "github.com/ggid/ggid/pkg/errors"
	"github.com/ggid/ggid/pkg/httputil"
	"github.com/ggid/ggid/pkg/i18n"
	ggidmw "github.com/ggid/ggid/pkg/middleware"
	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/pkg/sysconfig"
	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/repository"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/ggid/ggid/services/auth/internal/tap"
	"github.com/ggid/ggid/services/auth/internal/webauthn"
	"github.com/google/uuid"
)

// Handler is the HTTP handler for the Auth Service.
type Handler struct {
	authSvc                 *service.AuthService
	apiKeysStore            apiKeysStore // (#1006 R80) test seam: nil -> pool-backed apiKeyRepo
	mux                     *http.ServeMux
	socialReg               *social.Registry
	hooks                   *service.HookManager
	idpConfigs              map[string]*service.IdPConfig
	idpMu                   sync.RWMutex // (#947 R55) guards idpConfigs: bare map = concurrent POST/GET/DELETE is a runtime fatal (process crash)
	translator              *i18n.Translator
	tsHandler               *TrustStoreHandler
	sysconfigStore          sysconfig.Store
	auditPublisher          *audit.Publisher
	waCredStore             webauthn.CredentialStore
	waHandler               *webauthn.Handler
	revocationMgr           *service.SessionRevocationManager
	breakGlassRepo          *repository.BreakGlassRepository
	authMethodPolicyRepo    *repository.AuthMethodPolicyRepository
	passwordDeprecationRepo *repository.PasswordDeprecationRepository
	enrollmentNudgeRepo     *repository.EnrollmentNudgeRepository
	aaguidAllowlistRepo     *repository.AAGUIDAllowlistRepository
	tapEngine               *tap.Engine
	migrationEngine         *jitMigrationEngine
	attrMapRepo             *attributeMappingRepo
	pool                    *pgxpool.Pool
	rdb                     *redis.Client
	delRepo                 *delegationRepo
	tapPolicyRepo           *repository.TAPPolicyRepository
	capRepo                 *repository.ConditionalAccessRepository
	caeRepo                 *repository.CAERepository
	policyCheckFn           PolicyCheckFunc
	smsSender               service.SMSSender
	otpService              *service.OTPService
	memMapRepo              *authMemoryMapRepo
	verificationRepo        *verificationRepo
	emailRepo               *emailRepo
	keyRotationRepo         *keyRotationRepo
	registrationConfigRepo  registrationConfigStore
	internalSecret          string
	internalPrevSecret      string

	// Test seams for the social sign-in flow. Production leaves them nil and
	// the DB-backed implementations below run; unit tests substitute them to
	// exercise the handlers without a database or a live provider.
	socialConfigLoader        socialConfigLoader
	clientSocialConfigLoader  clientSocialConfigLoader
	socialConnectorFactory    socialConnectorFactory
	socialUserProvisioner     socialUserProvisioner
	socialTicketIssuer        socialTicketIssuer
	socialLegacyTokenIssuer   socialLegacyTokenIssuer
	socialLinkAuthenticator   socialLinkAuthenticator
	socialPasswordlessAccount socialPasswordlessAccount
	socialUserCreator         socialUserProvisioner
	socialIdentityOwner       socialIdentityOwner
	socialConnectorLister     socialConnectorLister

	// Test seams for the anonymous device session (R279): nil in production,
	// where the pool-backed store and the HTTP call to the OAuth token
	// endpoint run (anonymous.go).
	anonymousStore anonymousStore
	ticketRedeemer ticketRedeemer
	// anonymousAuditSink receives the anonymous.* events in tests; nil ->
	// auditPublisher.
	anonymousAuditSink interface{ PublishAsync(audit.Event) }
	// anonymousAdopter and anonymousBearer are the seams of action=adopt at
	// the account choice (social_adopt.go): nil in production, where the
	// pool-backed conversion and the Bearer check of the header run.
	anonymousAdopter anonymousAdopter
	anonymousBearer  anonymousBearerResolver
	// accountAnonymous is the test seam of accountIsAnonymous (the anonymous
	// device user's deletion, R279); nil -> the pool-backed read.
	accountAnonymous func(ctx context.Context, userID, tenantID uuid.UUID) bool
}

// New creates a new Auth Service HTTP handler.

// devModeEnabled (#687 R65) unifies the three divergent dev/test flags: the
// fleet convention GGID_ENV in {test,dev} plus the bare DEV_MODE and
// GGID_DEV_MODE aliases. The four token-log gates previously keyed on the
// bare DEV_MODE only, so a fleet that sets just GGID_ENV=production (or
// GGID_DEV_MODE) left the magic-link / email-change token logs uncontrolled.
func devModeEnabled() bool {
	return service.DevModeEnabled()
}
func New(authSvc *service.AuthService) *Handler {
	h := &Handler{
		authSvc:    authSvc,
		socialReg:  social.NewRegistry(),
		hooks:      service.NewHookManager(),
		idpConfigs: make(map[string]*service.IdPConfig),
		idpMu:      sync.RWMutex{},
		translator: i18n.NewTranslator("en"),
		tsHandler:  NewTrustStoreHandler(),
	}
	if natsURL := os.Getenv("NATS_URL"); natsURL != "" {
		if pub, err := audit.NewPublisher(context.Background(), natsURL); err == nil {
			h.auditPublisher = pub
			log.Println("Auth: audit publisher connected to NATS")
		} else {
			log.Printf("Auth: audit publisher disabled (%v)", err)
		}
	}
	h.registerRoutes()
	return h
}

// SetWebAuthnCredentialStore injects a DB-backed credential store for WebAuthn.
// Must be called after New(). Also updates the already-created waHandler.
func (h *Handler) SetWebAuthnCredentialStore(store webauthn.CredentialStore) {
	h.waCredStore = store
	if h.waHandler != nil {
		h.waHandler.SetCredentialStore(store)
	}
}

// SetSessionRevocationManager injects the CAE Phase 2 session revocation manager.
func (h *Handler) SetSessionRevocationManager(mgr *service.SessionRevocationManager) {
	h.revocationMgr = mgr
}

// SetSMSSender injects the SMS provider for phone OTP.
func (h *Handler) SetSMSSender(sender service.SMSSender) {
	h.smsSender = sender
}

// SetInternalAuthSecret configures HMAC internal-auth verification for
// internal endpoints (e.g. /api/v1/auth/internal/revoke-user).
func (h *Handler) SetInternalAuthSecret(secret, prevSecret string) {
	h.internalSecret = secret
	h.internalPrevSecret = prevSecret
}

// SetSysconfigStore injects the system config store for hot-reloadable settings.
func (h *Handler) SetSysconfigStore(store sysconfig.Store) {
	h.sysconfigStore = store
}

func (h *Handler) SetMemMapRepo(repo *authMemoryMapRepo) {
	h.memMapRepo = repo
	globalMemMapRepo = repo
}

// SetMigrationEngine injects the JIT migration engine.
func (h *Handler) SetMigrationEngine(e *jitMigrationEngine) {
	h.migrationEngine = e
}

// SetAttrMapRepo injects the attribute mapping repository.
func (h *Handler) SetAttrMapRepo(r *attributeMappingRepo) {
	h.attrMapRepo = r
}

// SetPool injects the DB pool for direct queries (account linking, etc).
//
// The WebAuthn handler is built in New() before this pool exists, so without
// re-applying here the admin-managed WebAuthn settings (sys_config.webauthn_config:
// rp_id / rp_name / rp_origins) never took effect at runtime: the handler kept
// its built-in default origins and every passkey ceremony originating from a
// console origin outside that list failed origin validation, surfacing as
// SECURITY_ERROR "Security verification failed". Must run before serving.
func (h *Handler) SetPool(pool *pgxpool.Pool) {
	h.pool = pool
	if pool == nil || h.waHandler == nil {
		return
	}
	if dbCfg, ok := h.loadWebAuthnDBConfig(context.Background()); ok {
		h.applyWebAuthnDBConfig(dbCfg)
	}
}

// webAuthnDBConfig mirrors the admin-managed sys_config.webauthn_config row.
type webAuthnDBConfig struct {
	RPID      string   `json:"rp_id"`
	RPName    string   `json:"rp_name"`
	RPOrigins []string `json:"rp_origins"`
}

// loadWebAuthnDBConfig reads the persisted WebAuthn RP configuration.
// Returns ok=false when there is no pool, the row is missing or unparsable.
func (h *Handler) loadWebAuthnDBConfig(ctx context.Context) (webAuthnDBConfig, bool) {
	if h.pool == nil {
		return webAuthnDBConfig{}, false
	}
	var configJSON []byte
	err := h.pool.QueryRow(ctx, `SELECT value::text FROM sys_config WHERE key = 'webauthn_config'`).Scan(&configJSON)
	if err != nil || len(configJSON) == 0 {
		return webAuthnDBConfig{}, false
	}
	return parseWebAuthnDBConfig(configJSON)
}

// parseWebAuthnDBConfig parses the sys_config.webauthn_config JSON value.
func parseWebAuthnDBConfig(configJSON []byte) (webAuthnDBConfig, bool) {
	var cfg webAuthnDBConfig
	if err := json.Unmarshal(configJSON, &cfg); err != nil {
		return webAuthnDBConfig{}, false
	}
	if cfg.RPID == "" && cfg.RPName == "" && len(cfg.RPOrigins) == 0 {
		return webAuthnDBConfig{}, false
	}
	return cfg, true
}

// applyWebAuthnDBConfig pushes the DB-backed RP configuration onto the live
// WebAuthn handler. Empty fields keep the current (env/default) setting.
func (h *Handler) applyWebAuthnDBConfig(cfg webAuthnDBConfig) {
	if h.waHandler == nil {
		return
	}
	h.waHandler.ApplyRPConfig(cfg.RPID, cfg.RPName, cfg.RPOrigins)
	if len(cfg.RPOrigins) > 0 {
		log.Printf("webauthn: applied admin config rp_id=%q rp_origins=%v", h.waHandler.RPID(), cfg.RPOrigins)
	}
}

// SetRedis injects the Redis client for auth tickets.
func (h *Handler) SetRedis(rdb *redis.Client) {
	h.rdb = rdb
	// Wire auth ticket issuer into WebAuthn handler.
	if h.waHandler != nil && rdb != nil {
		// Re-init waHandler with ticket issuer
		// The handler was already created; we inject the issuer via a closure.
		h.waHandler.SetTicketIssuer(func(ctx context.Context, tenantID, userID uuid.UUID, scopes []string) (string, error) {
			return h.issueAuthTicket(ctx, tenantID, userID, scopes)
		})
	}
}

// SetDelegationRepo injects the delegation repository.
func (h *Handler) SetDelegationRepo(r *delegationRepo) {
	h.delRepo = r
}

// globalMemMapRepo is a package-level reference for non-handler functions.
var globalMemMapRepo *authMemoryMapRepo

// t translates a message key for the given request's locale.
func (h *Handler) t(r *http.Request, key string) string {
	locale := i18n.ResolveLocale(r.Header.Get("Accept-Language"), "en")
	return h.translator.Translate(locale, key)
}

// writeErrorT writes a JSON error with i18n-translated message.
func (h *Handler) writeErrorT(w http.ResponseWriter, r *http.Request, status int, key string) {
	ggiderrors.WriteSimpleAPIError(w, status, httpStatusToCode(status), h.t(r, key))
}

func (h *Handler) registerRoutes() {
	h.mux = http.NewServeMux()
	h.mux.HandleFunc("/healthz", h.healthz)
	h.mux.HandleFunc("/readyz", h.readyz)
	h.mux.Handle("/metrics", promhttp.Handler())
	h.mux.HandleFunc("/api/v1/auth/verify", h.verifyCredentials)
	// (R279) an anonymous device session: no credentials, X-Tenant-ID and
	// {device_id, platform, client_id}; answers a token set for the device's
	// anonymous user (anonymous.go).
	h.mux.HandleFunc("/api/v1/auth/anonymous", h.anonymousSession)
	h.mux.HandleFunc("/api/v1/auth/register", h.register)
	h.mux.HandleFunc("/api/v1/auth/logout", h.logout)
	h.mux.HandleFunc("/api/v1/auth/password/forgot", h.forgotPassword)
	h.mux.HandleFunc("/api/v1/auth/credentials/", h.handleCredentialVault)
	h.mux.HandleFunc("/api/v1/auth/credentials/store", h.handleCredentialVault)
	h.mux.HandleFunc("/api/v1/auth/session-timeout", h.handleSessionTimeout)
	h.mux.HandleFunc("/api/v1/auth/devices/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/trust-score") {
			h.handleDeviceTrustScore(w, r)
		} else if strings.HasSuffix(r.URL.Path, "/report") {
			h.handleDeviceReport(w, r)
		} else {
			writeError(w, http.StatusNotFound, "not found")
		}
	})
	h.mux.HandleFunc("/api/v1/auth/password/reset", h.resetPassword)

	// Password reset — arch-spec routes (aliases)
	h.mux.HandleFunc("/api/v1/auth/forgot-password", h.forgotPassword)
	h.mux.HandleFunc("/api/v1/auth/reset-password", h.resetPassword)
	h.mux.HandleFunc("/api/v1/auth/password/change", h.changePassword)
	h.mux.HandleFunc("/api/v1/auth/change-password", h.changePassword)
	h.mux.HandleFunc("/api/v1/auth/sessions", h.handleSessions)
	h.mux.HandleFunc("/api/v1/admin/config", h.handleAdminConfig)
	h.mux.HandleFunc("/api/v1/admin/config/", h.handleAdminConfig)
	h.mux.HandleFunc("/api/v1/auth/mfa/setup", h.mfaSetup)
	h.mux.HandleFunc("/api/v1/auth/mfa/enroll", h.mfaSetup)
	h.mux.HandleFunc("/api/v1/auth/mfa/verify", h.mfaVerify)
	h.mux.HandleFunc("/api/v1/auth/mfa/disable", h.mfaDisable)
	h.mux.HandleFunc("/api/v1/auth/account/delete", h.handleAccountDeletion)
	h.mux.HandleFunc("/api/v1/auth/mfa/methods", h.handleMFAMethods)
	h.mux.HandleFunc("/api/v1/auth/mfa/radius/verify", h.handleMFARadiusVerify)
	h.mux.HandleFunc("/api/v1/auth/mfa/yubikey/verify", h.handleMFAYubiKeyVerify)

	// Backup codes (MFA recovery codes)
	h.mux.HandleFunc("/api/v1/auth/mfa/backup-codes", h.backupCodesRemaining) // GET alias
	h.mux.HandleFunc("/api/v1/auth/mfa/backup-codes/generate", h.backupCodesGenerate)
	h.mux.HandleFunc("/api/v1/auth/mfa/backup-codes/remaining", h.backupCodesRemaining)
	h.mux.HandleFunc("/api/v1/auth/mfa/backup", h.backupCodesGenerate) // Console alias

	// Password policy config endpoint
	h.mux.HandleFunc("/api/v1/auth/password/policy", h.passwordPolicy)
	h.mux.HandleFunc("/api/v1/auth/password-policy", h.passwordPolicy)
	h.mux.HandleFunc("/api/v1/auth/password/strength", h.handlePasswordStrength)

	// Password history summary
	h.mux.HandleFunc("/api/v1/auth/password-history", h.passwordHistory)

	// Account lockout policy config
	h.mux.HandleFunc("/api/v1/auth/lockout-policy", h.lockoutPolicy)

	// Passkey autofill (conditional mediation)
	h.mux.HandleFunc("/api/v1/auth/webauthn/autofill", h.passkeyAutofill)

	// Magic Link (passwordless login) — send only, verification via OAuth flow
	h.mux.HandleFunc("/api/v1/auth/magic-link", h.magicLink)

	// Email verification
	h.mux.HandleFunc("/api/v1/auth/email/verify", h.emailVerify)
	h.mux.HandleFunc("/api/v1/auth/email/resend", h.emailResend)

	// Email verification — arch-spec routes
	h.mux.HandleFunc("/api/v1/auth/send-verification", h.sendVerification)
	h.mux.HandleFunc("/api/v1/auth/verify-email", h.verifyEmail)

	// Phone OTP — send only, verification via OAuth flow
	h.mux.HandleFunc("/api/v1/auth/phone/send", h.phoneOTPSend)

	// Step-up authentication
	h.mux.HandleFunc("/api/v1/auth/stepup/challenge", h.stepUpChallenge)
	h.mux.HandleFunc("/api/v1/auth/stepup/verify", h.stepUpVerify)

	// Logout all devices
	h.mux.HandleFunc("/api/v1/auth/logout-all", h.logoutAll)

	// Session management: force logout, concurrent session limits, device fingerprint
	h.mux.HandleFunc("/api/v1/auth/sessions/force-logout", h.forceLogout)
	h.mux.HandleFunc("/api/v1/auth/sessions/limit", h.sessionLimit)
	h.mux.HandleFunc("/api/v1/auth/sessions/revoke", h.handleRevokeSessions)
	h.mux.HandleFunc("/api/v1/auth/sessions/revoke-user", h.handleRevokeUser)
	h.mux.HandleFunc("/api/v1/auth/invalidate-sessions/", h.handleInvalidateSessions)
	h.mux.HandleFunc("/api/v1/auth/multi-hash/verify", h.handleMultiHashVerify)
	h.mux.HandleFunc("/api/v1/auth/multi-hash/rehash/", h.handleMultiHashRehash)

	// Legacy migration admin endpoints.
	h.mux.HandleFunc("/api/v1/admin/migration/config", h.handleMigrationConfig)
	h.mux.HandleFunc("/api/v1/admin/migration/stats", h.handleMigrationStats)
	h.mux.HandleFunc("/api/v1/admin/migration/test", h.handleMigrationTest)
	h.mux.HandleFunc("/api/v1/admin/migration/mappings", h.handleAttrMappings)
	h.mux.HandleFunc("/api/v1/admin/migration/mappings/", h.handleAttrMappings)
	h.mux.HandleFunc("/api/v1/auth/internal/revoke-user", h.handleInternalRevokeUser)
	h.mux.HandleFunc("/api/v1/auth/password-pepper/rotate", h.handlePepperRotate)
	h.mux.HandleFunc("/api/v1/auth/password-pepper/status", h.handlePepperStatus)
	h.mux.HandleFunc("/api/v1/auth/webauthn/passwordless/begin", h.handleWebAuthnPasswordlessBegin)
	h.mux.HandleFunc("/api/v1/auth/webauthn/passwordless/finish", h.handleWebAuthnPasswordlessFinish)
	h.mux.HandleFunc("/api/v1/auth/sessions/bind-device", h.handleDeviceBind)
	h.mux.HandleFunc("/api/v1/auth/sessions/check-device", h.handleDeviceCheck)
	h.mux.HandleFunc("/api/v1/auth/sessions/unbind-device", h.handleDeviceUnbind)
	// Self-service registration + verification + password reset.
	h.mux.HandleFunc("/api/v1/auth/profile", h.handleProfileUpdate)
	// Email provider config + test.
	h.mux.HandleFunc("/api/v1/admin/email/config", h.handleEmailConfig)
	h.mux.HandleFunc("/api/v1/admin/email/test", h.handleEmailTest)
	// JWT Key Rotation Engine.
	h.mux.HandleFunc("/api/v1/admin/keys", h.handleKeyList)
	h.mux.HandleFunc("/api/v1/admin/keys/history", h.handleKeyHistory)
	h.mux.HandleFunc("/api/v1/admin/keys/rotate/", h.handleKeyRotate)

	// Login attempt logging
	h.mux.HandleFunc("/api/v1/auth/login-attempts", h.loginAttempts)
	h.mux.HandleFunc("/api/v1/auth/login-attempts/", h.handleLoginAttemptsReset)

	// Adaptive MFA: risk-based step-up authentication
	h.mux.HandleFunc("/api/v1/auth/risk-assess", h.riskAssess)

	// Auth hooks (Auth0 Actions equivalent)
	h.mux.HandleFunc("/api/v1/auth/hooks", h.manageHooks)

	// WebAuthn route aliases under /api/v1/auth/webauthn/ — dispatch to passkey handlers
	// WebAuthn route aliases — now point to the full go-webauthn handler.
	// These exist for SDK backwards compatibility (SDKs POST to these URLs).
	// The full handler at /api/v1/webauthn/* is registered via RegisterRoutes().
	h.mux.HandleFunc("/api/v1/auth/webauthn/register/begin", h.handleWebAuthnRegisterBeginAlias)
	h.mux.HandleFunc("/api/v1/auth/webauthn/register/finish", h.handleWebAuthnRegisterFinishAlias)
	h.mux.HandleFunc("/api/v1/auth/webauthn/login/begin", h.handleWebAuthnLoginBeginAlias)
	h.mux.HandleFunc("/api/v1/auth/webauthn/login/finish", h.handleWebAuthnLoginFinishAlias)
	h.mux.HandleFunc("/api/v1/auth/webauthn/credentials", h.handleWebAuthnListCredentials)
	h.mux.HandleFunc("/api/v1/auth/webauthn/credentials/", h.handleWebAuthnDeleteCredential)

	// Passwordless (WebAuthn-only) registration + login
	h.mux.HandleFunc("/api/v1/auth/passwordless/register", h.passwordlessRegister)

	// MFA WebAuthn (second factor via passkey)
	h.mux.HandleFunc("/api/v1/auth/mfa/webauthn/begin", h.mfaWebAuthnBegin)
	h.mux.HandleFunc("/api/v1/auth/mfa/webauthn/finish", h.mfaWebAuthnFinish)

	// IdP federation config
	h.mux.HandleFunc("/api/v1/idp/config", h.idpConfig)

	// Email change (dual confirmation)
	h.mux.HandleFunc("/api/v1/auth/email/change", h.emailChange)
	h.mux.HandleFunc("/api/v1/auth/email/change/confirm", h.emailChangeConfirm)

	// Email change — arch-spec routes
	h.mux.HandleFunc("/api/v1/auth/change-email", h.changeEmail)
	h.mux.HandleFunc("/api/v1/auth/verify-email-change", h.verifyEmailChange)

	// Remember device (trusted devices)
	h.mux.HandleFunc("/api/v1/auth/device", h.rememberDevice)

	// Auth0 Lock compatible hosted login
	h.mux.HandleFunc("/authorize", h.authorize)
	h.mux.HandleFunc("/dbconnections/signup", h.dbConnectionsSignup)

	// Social login endpoints
	// Social login is handled via OAuth authorize flow, not direct token issuance.

	// Step-up check endpoint
	h.mux.HandleFunc("/api/v1/auth/step-up-check", h.stepUpCheck)
	h.mux.HandleFunc("/api/v1/auth/step-up", h.stepUpTrigger)

	// Security: password policy configuration (arch-spec path)
	h.mux.HandleFunc("/api/v1/security/password-policy", h.securityPasswordPolicy)

	// WebAuthn / Passkey endpoints (nil credential store = skeleton mode)
	// Try DB-backed config first, fallback to env vars
	rpID := os.Getenv("WEBAUTHN_RP_ID")
	rpName := os.Getenv("WEBAUTHN_RP_NAME")
	var waOpts []webauthn.HandlerOption

	if h.pool != nil {
		// Constructions that already own a pool at New() time. In the real
		// wiring (cmd/auth) the pool is injected afterwards via SetPool, which
		// re-applies this DB config to the already-built waHandler.
		if dbCfg, ok := h.loadWebAuthnDBConfig(context.Background()); ok {
			if dbCfg.RPID != "" {
				rpID = dbCfg.RPID
			}
			if dbCfg.RPName != "" {
				rpName = dbCfg.RPName
			}
			if len(dbCfg.RPOrigins) > 0 {
				waOpts = append(waOpts, webauthn.WithOrigins(dbCfg.RPOrigins))
			}
		}
	}

	if rpID == "" {
		rpID = "ggid.dev"
	}
	if rpName == "" {
		rpName = "GGID Platform"
	}

	// Env origins as fallback if DB didn't provide them
	if len(waOpts) == 0 {
		if originsStr := os.Getenv("WEBAUTHN_RP_ORIGINS"); originsStr != "" {
			origins := strings.Split(originsStr, ",")
			for i := range origins {
				origins[i] = strings.TrimSpace(origins[i])
			}
			waOpts = append(waOpts, webauthn.WithOrigins(origins))
		}
	}

	// WA-12: Mobile app integration env vars
	if androidPkg := os.Getenv("WEBAUTHN_ANDROID_PACKAGE"); androidPkg != "" {
		androidSHA := os.Getenv("WEBAUTHN_ANDROID_SHA256")
		waOpts = append(waOpts, webauthn.WithAndroidAssetLinks(androidPkg, androidSHA))
	}
	if iosStr := os.Getenv("WEBAUTHN_IOS_APP_IDS"); iosStr != "" {
		iosIDs := strings.Split(iosStr, ",")
		for i := range iosIDs {
			iosIDs[i] = strings.TrimSpace(iosIDs[i])
		}
		waOpts = append(waOpts, webauthn.WithIOSAppSiteAssociation(iosIDs))
	}
	// Auth ticket issuer is injected after Redis is wired (see SetRedis).

	webauthnHandler, err := webauthn.NewHandler(rpID, rpName, h.waCredStore, waOpts...)
	if err != nil {
		log.Printf("warning: webauthn init failed: %v", err)
	} else {
		h.waHandler = webauthnHandler
		// (#383 R189) allowlist enforcement gate - order-safe with
		// SetAAGUIDAllowlistRepo whichever runs first.
		if h.aaguidAllowlistRepo != nil {
			webauthnHandler.SetAAGUIDGate(h.aaguidAllowlistRepo)
		}
		// A passkey signs its account in only while the account may sign in at
		// all. Deleted, disabled and locked accounts do not - the password
		// login's own rule, asked of the passkey login too. Order-safe: the
		// auth service is set by New, before this runs.
		if h.authSvc != nil {
			webauthnHandler.SetAccountChecker(h.authSvc.AccountMaySignIn)
		}
		webauthnHandler.RegisterRoutes(h.mux)
	}

	// --- Wired feature routes ---
	h.mux.HandleFunc("/api/v1/auth/impersonate", h.handleImpersonate)
	h.mux.HandleFunc("/api/v1/auth/impersonate/revoke", h.handleImpersonateRevoke)
	h.mux.HandleFunc("/api/v1/auth/webauthn/conditional", h.handleConditionalUI)
	h.mux.HandleFunc("/api/v1/notifications/send", h.handleSendNotification)
	h.mux.HandleFunc("/api/v1/auth/expiry-status", h.handleExpiryStatus)
	h.mux.HandleFunc("/api/v1/auth/password-breach-check", h.handleBreachCheck)
	h.mux.HandleFunc("/api/v1/auth/password-breach/notify", h.handlePasswordBreachNotify)
	h.mux.HandleFunc("/api/v1/auth/detect-credential-stuffing", h.handleDetectCredentialStuffing)
	h.mux.HandleFunc("/api/v1/auth/adaptive-mfa/evaluate", h.handleAdaptiveMFA)
	h.mux.HandleFunc("/api/v1/auth/biometric/enroll", h.handleBiometricEnroll)
	h.mux.HandleFunc("/api/v1/auth/biometric/verify", h.handleBiometricVerify)
	h.mux.HandleFunc("/api/v1/auth/sessions/", h.handleSessionReevaluate)
	h.mux.HandleFunc("/api/v1/auth/email-otp/send", h.handleOTPSend)
	h.mux.HandleFunc("/api/v1/auth/email-otp/verify", h.handleOTPVerify)
	h.mux.HandleFunc("/api/v1/auth/otp/send", h.handleOTPSend)
	h.mux.HandleFunc("/api/v1/auth/otp/verify", h.handleOTPVerify)
	h.mux.HandleFunc("/api/v1/auth/sms-otp/send", h.handleOTPSend)
	h.mux.HandleFunc("/api/v1/auth/sms-otp/verify", h.handleOTPVerify)
	h.mux.HandleFunc("/api/v1/auth/login/orchestrate", h.handleLoginOrchestrate)
	h.mux.HandleFunc("/api/v1/auth/sessions/stream", h.handleSessionStream)
	h.mux.HandleFunc("/api/v1/auth/password-history-check", h.handlePasswordHistoryCheck)
	h.mux.HandleFunc("/api/v1/auth/password-reset/", h.handlePasswordReset)
	h.mux.HandleFunc("/api/v1/auth/login-notify", h.handleLoginNotify)
	h.mux.HandleFunc("/api/v1/auth/login-notify/config", h.handleLoginNotify)
	h.mux.HandleFunc("/api/v1/auth/devices/register", h.handleDeviceFingerprint)
	h.mux.HandleFunc("/api/v1/auth/devices/list", h.handleDeviceFingerprint)
	h.mux.HandleFunc("/api/v1/auth/mfa/jit-enroll", h.handleJITMFAEnroll)
	h.mux.HandleFunc("/api/v1/auth/sessions/hijack-check", h.handleHijackCheck)
	h.mux.HandleFunc("/api/v1/auth/credential-stuffing/block", h.handleCredentialStuffing)
	h.mux.HandleFunc("/api/v1/auth/credential-stuffing/blocked", h.handleCredentialStuffing)
	h.mux.HandleFunc("/api/v1/auth/breach-warnings", h.handleBreachWarnings)
	h.mux.HandleFunc("/api/v1/auth/password-entropy/check", h.handlePasswordEntropy)
	h.mux.HandleFunc("/api/v1/auth/devices/trusted", h.handleTrustedDevices)
	h.mux.HandleFunc("/api/v1/auth/devices/trusted/", h.handleTrustedDevices)
	h.mux.HandleFunc("/api/v1/auth/passkeys/status", h.handlePasskeyStatus)
	h.mux.HandleFunc("/api/v1/auth/login-policy", h.handleLoginPolicy)
	h.mux.HandleFunc("/api/v1/auth/api-keys", h.handleAPIKeys)
	h.mux.HandleFunc("/api/v1/auth/api-keys/", h.handleAPIKeys)
	h.mux.HandleFunc("/api/v1/auth/access-keys", h.handleAccessKeys)
	h.mux.HandleFunc("/api/v1/auth/access-keys/", h.handleAccessKeys)
	h.mux.HandleFunc("/api/v1/auth/break-glass/history", h.handleBreakGlass)
	h.mux.HandleFunc("/api/v1/auth/break-glass/activate", h.handleBreakGlass)
	h.mux.HandleFunc("/api/v1/admin/feature-flags", h.handleFeatureFlags)
	h.mux.HandleFunc("/api/v1/admin/feature-flags/", h.handleFeatureFlags)
	h.mux.HandleFunc("/api/v1/certificates", h.handleCertificatesV2)
	h.mux.HandleFunc("/api/v1/certificates/", h.handleCertificatesV2)
	h.mux.HandleFunc("/api/v1/auth/login-velocity", h.handleLoginVelocity)
	h.mux.HandleFunc("/api/v1/auth/sessions/enforce-limit", h.handleSessionLimit)
	h.mux.HandleFunc("/api/v1/auth/sessions/limits", h.handleSessionLimit)
	h.mux.HandleFunc("/api/v1/auth/password-policy/check", h.handlePasswordPolicyCheck)
	h.mux.HandleFunc("/api/v1/auth/mfa/factors", h.handleMFAFactors)
	h.mux.HandleFunc("/api/v1/auth/mfa/factors/", h.handleMFAFactors)
	h.mux.HandleFunc("/api/v1/auth/login-analytics", h.handleLoginAnalytics)
	h.mux.HandleFunc("/api/v1/auth/rate-limits", h.handleRateLimits)
	h.mux.HandleFunc("/api/v1/auth/password-strength/distribution", h.handlePasswordStrengthDist)
	h.mux.HandleFunc("/api/v1/auth/login-geo/enrich", h.handleLoginGeoEnrich)
	h.mux.HandleFunc("/api/v1/auth/risk-notify", h.handleRiskNotify)
	h.mux.HandleFunc("/api/v1/auth/password-reset/analytics", h.handlePasswordResetAnalytics)
	h.mux.HandleFunc("/api/v1/auth/credential-exposure", h.handleCredentialExposure)
	h.mux.HandleFunc("/api/v1/auth/detect-password-spray", h.handleDetectPasswordSpray)
	h.mux.HandleFunc("/api/v1/auth/token-reuse-check", h.handleTokenReuseCheck)
	h.mux.HandleFunc("/api/v1/auth/sessions/anomaly-score", h.handleSessionAnomalyScore)
	h.mux.HandleFunc("/api/v1/auth/vpn-check", h.handleVPNCheck)
	h.mux.HandleFunc("/api/v1/auth/detect-impossible-travel", h.handleDetectImpossibleTravel)
	h.mux.HandleFunc("/api/v1/auth/geofencing", h.handleGeofencing)
	h.mux.HandleFunc("/api/v1/auth/throttle-status", h.handleThrottleStatus)
	h.mux.HandleFunc("/api/v1/auth/rotation-reminders", h.handleRotationReminders)
	h.mux.HandleFunc("/api/v1/auth/password-policy/audit", h.handlePasswordPolicyAudit)
	h.mux.HandleFunc("/api/v1/auth/login-flow/record", h.handleLoginFlowRecord)
	h.mux.HandleFunc("/api/v1/auth/sessions/device-binding-status", h.handleDeviceBindingStatus)
	h.mux.HandleFunc("/api/v1/auth/replay-check", h.handleReplayCheck)
	h.mux.HandleFunc("/api/v1/auth/password-history/config", h.handlePasswordHistoryConfig)
	h.mux.HandleFunc("/api/v1/auth/sessions/termination-reasons", h.handleTerminationReasons)
	h.mux.HandleFunc("/api/v1/auth/risk/aggregate", h.handleRiskAggregate)
	h.mux.HandleFunc("/api/v1/auth/login-patterns/", h.handleLoginPatterns)
	h.mux.HandleFunc("/api/v1/auth/hijack/timeline", h.handleHijackTimeline)
	h.mux.HandleFunc("/api/v1/auth/passwordless/stats", h.handlePasswordlessStats)
	h.mux.HandleFunc("/api/v1/auth/risk-scoring/config", h.handleRiskScoringConfig)
	h.mux.HandleFunc("/api/v1/auth/stats/credential-stuffing", h.handleCredentialStuffingStats)
	h.mux.HandleFunc("/api/v1/auth/fraud/score", h.handleFraudScore)
	h.mux.HandleFunc("/api/v1/auth/velocity-rules", h.handleVelocityRules)
	h.mux.HandleFunc("/api/v1/auth/threat-intel/feed", h.handleThreatIntelFeed)
	h.mux.HandleFunc("/api/v1/auth/device-fingerprint/analytics", h.handleDeviceFingerprintAnalytics)
	h.mux.HandleFunc("/api/v1/auth/privilege-escalation/detect", h.handlePrivilegeEscalationDetect)
	h.mux.HandleFunc("/api/v1/auth/synthetic-identity/detect", h.handleSyntheticIdentityDetect)
	h.mux.HandleFunc("/api/v1/auth/tor-vpn/detect", h.handleTorVPNDetect)
	h.mux.HandleFunc("/api/v1/auth/lateral-movement/detect", h.handleLateralMovementDetect)
	h.mux.HandleFunc("/api/v1/auth/golden-ticket/detect", h.handleGoldenTicketDetect)
	h.mux.HandleFunc("/api/v1/auth/dlp/policies", h.handleDLPPoliciesCRUD)
	h.mux.HandleFunc("/api/v1/auth/dlp/policies/", h.handleDLPPoliciesCRUD)
	h.mux.HandleFunc("/api/v1/dlp/policies", h.handleDLPPoliciesCRUD)
	h.mux.HandleFunc("/api/v1/dlp/policies/", h.handleDLPPoliciesCRUD)
	h.mux.HandleFunc("/api/v1/dlp/scan", h.handleDLPScan)
	h.mux.HandleFunc("/api/v1/auth/stats/social-providers", h.handleSocialProvidersStats)
	// Social login OAuth flow — public (pre-auth) endpoints.
	h.mux.HandleFunc("/api/v1/auth/social/connectors", h.listSocialConnectors) // must be before /social/
	h.mux.HandleFunc(socialProvisionPath, h.handleSocialProvision)             // exact path: wins over the /social/ prefix
	h.mux.HandleFunc("/api/v1/auth/social/", h.handleSocialLogin)
	h.mux.HandleFunc("/api/v1/auth/anomaly/detect", h.handleAnomalyDetect)
	h.mux.HandleFunc("/api/v1/auth/brute-force/config", h.handleBruteForceConfig)
	h.mux.HandleFunc("/api/v1/auth/webauthn/config", h.handleWebAuthnConfig)
	h.mux.HandleFunc("/api/v1/auth/webauthn/credentials/valid-ids", h.handleWebAuthnValidIDs)
	h.mux.HandleFunc("/api/v1/auth/passwordless/config", h.handlePasswordlessConfig)
	h.mux.HandleFunc("/api/v1/auth/adaptive-auth/config", h.handleAdaptiveAuthConfig)
	h.mux.HandleFunc("/api/v1/auth/mfa/challenge-config", h.handleMFAChallengeConfig)
	h.mux.HandleFunc("/api/v1/auth/geo-fencing/config", h.handleGeoFencingConfig)
	h.mux.HandleFunc("/api/v1/auth/session-timeout/config", h.handleSessionTimeoutConfig)
	h.mux.HandleFunc("/api/v1/auth/password-policy/config", h.handlePasswordPolicyConfig)
	h.mux.HandleFunc("/api/v1/auth/lockout-policy/config", h.handleLockoutPolicyConfig)
	h.mux.HandleFunc("/api/v1/auth/email-template/config", h.handleEmailTemplateConfig)
	h.mux.HandleFunc("/api/v1/auth/notification-preferences", h.handleNotificationPreferences)
	h.mux.HandleFunc("/api/v1/notification/preferences", h.handleNotificationPreferences) // alias for Console
	h.mux.HandleFunc("/api/v1/auth/session-binding/config", h.handleSessionBindingConfig)
	h.mux.HandleFunc("/api/v1/auth/mfa/config", h.handleMFAConfig)
	h.mux.HandleFunc("/api/v1/auth/impersonation/config", h.handleImpersonationConfig)
	h.mux.HandleFunc("/api/v1/auth/credentials/rotation/due", h.handleRotationDue)
	h.mux.HandleFunc("/api/v1/auth/credentials/rotation", h.handleRotationRoute)
	h.mux.HandleFunc("/api/v1/auth/credentials/rotation/execute", h.handleRotationRoute)
	// Old /api/v1/auth/passkey/* routes removed — use /api/v1/webauthn/* instead.
	h.mux.HandleFunc("/api/v1/auth/sessions/geo-stats", h.handleSessionGeoStats)
	h.mux.HandleFunc("/api/v1/auth/mfa/enrollment-stats", h.handleMFAEnrollmentStats)
	h.mux.HandleFunc("/api/v1/auth/devices/attest", h.handleDeviceAttest)

	// Frontend-facing routes (without /auth/ prefix, matched by gateway path rewriting)
	h.mux.HandleFunc("/api/v1/auth/me", h.handleAuthMe)
	h.mux.HandleFunc("/api/v1/auth/mfa/status", h.handleMFAStatus)
	h.mux.HandleFunc("/api/v1/auth/consent", h.handleConsent)
	h.mux.HandleFunc("/api/v1/auth/delegation", h.handleDelegation)
	h.mux.HandleFunc("/api/v1/auth/delegations", h.handleDelegations)
	h.mux.HandleFunc("/api/v1/auth/delegations/", h.handleDelegations)
	h.mux.HandleFunc("/api/v1/auth/account-linking", h.handleAccountLinking)
	h.mux.HandleFunc("/api/v1/auth/login-security", h.handleLoginSecurity)
	h.mux.HandleFunc("/api/v1/auth/introspection/config", h.handleIntrospectionConfig)
	h.mux.HandleFunc("/api/v1/auth/tokens", h.handleTokens)
	h.mux.HandleFunc("/api/v1/auth/notifications", h.handleNotifications)
	h.mux.HandleFunc("/api/v1/auth/device-bindings", h.handleDeviceBindings)

	// --- Trust Store & Certificate Management ---
	h.mux.HandleFunc("/api/v1/auth/trust-store/cas", h.tsHandler.HandleTrustStoreCAs)
	h.mux.HandleFunc("/api/v1/auth/trust-store/cas/", h.tsHandler.HandleTrustStoreCAs)
	h.mux.HandleFunc("/api/v1/auth/trust-store/verify", h.tsHandler.HandleVerifyCert)
	h.mux.HandleFunc("/api/v1/auth/certificates", h.tsHandler.HandleCertificates)
	h.mux.HandleFunc("/api/v1/auth/certificates/", h.tsHandler.HandleCertificates)
	h.mux.HandleFunc("/api/v1/auth/mtls/config", h.tsHandler.HandleMTLSConfig)
	h.mux.HandleFunc("/api/v1/auth/method-policies", h.handleAuthMethodPolicies)
	h.mux.HandleFunc("/api/v1/auth/method-policies/", h.handleAuthMethodPolicies)
	h.mux.HandleFunc("/api/v1/auth/password-deprecation", h.handlePasswordDeprecation)
	h.mux.HandleFunc("/api/v1/auth/enrollment/nudge/", h.handleEnrollmentNudge)
	h.mux.HandleFunc("/api/v1/auth/enrollment/dismiss", h.handleEnrollmentDismiss)
	h.mux.HandleFunc("/api/v1/auth/enrollment/campaigns", h.handleEnrollmentCampaigns)
	h.mux.HandleFunc("/api/v1/auth/enrollment/campaigns/", h.handleEnrollmentCampaigns)
	h.mux.HandleFunc("/api/v1/auth/webauthn/aaguid", h.handleAAGUIDAllowlist)
	h.mux.HandleFunc("/api/v1/auth/webauthn/aaguid/", h.handleAAGUIDAllowlist)
	h.mux.HandleFunc("/api/v1/auth/tap", h.handleTAP)
	h.mux.HandleFunc("/api/v1/auth/tap/", h.handleTAP)
	h.mux.HandleFunc("/api/v1/auth/conditional-access/", h.handleConditionalAccess)
	// SAML IdP endpoints
	h.mux.HandleFunc("/saml/metadata", h.handleSAMLMetadata)
	h.mux.HandleFunc("/saml/sso", h.handleSAMLSSO)
	h.mux.HandleFunc("/saml/acs", h.handleSAMLACS)
	h.mux.HandleFunc("/saml/config", h.handleSAMLConfig)
	h.mux.HandleFunc("/api/v1/authz/check", h.handleAuthzCheck)
	h.mux.HandleFunc("/api/v1/auth/cae/status", h.handleCAE)
	h.mux.HandleFunc("/api/v1/auth/cae/run", h.handleCAE)
	h.mux.HandleFunc("/api/v1/auth/cae/log", h.handleCAE)
	h.mux.HandleFunc("/api/v1/auth/cae/triggers", h.handleCAE)

	// Batch 3C: 14 additional auth endpoints
	h.registerBatch3CRoutes()

	// Self-service endpoints (user-scoped, JWT-authenticated)
	h.mux.HandleFunc("/api/v1/self-service/devices", h.handleSelfServiceDevices)
	h.mux.HandleFunc("/api/v1/self-service/devices/", h.handleSelfServiceDevices)
	h.mux.HandleFunc("/api/v1/self-service/sessions", h.handleSelfServiceSessions)
	h.mux.HandleFunc("/api/v1/self-service/mfa/", h.handleMFASelfRemove)

	// Admin MFA reset — allows admin to reset a user's MFA factors
	h.mux.HandleFunc("/api/v1/admin/mfa/reset", h.handleAdminMFAReset)

	// Per-tenant registration configuration (admin)
	h.mux.HandleFunc("/api/v1/auth/registration/config", h.handleRegistrationConfig)
	h.mux.HandleFunc("/api/v1/providers/status", h.handleProviderStatus)
	h.mux.HandleFunc("/api/v1/providers/config", h.handleProviderConfig)
	h.mux.HandleFunc("/api/v1/providers/password-policy", h.handlePasswordPolicyConfig)
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// (#326 R140) standard panic recovery from pkg/middleware: the old
	// hand-rolled recover (log.Printf!) carried no stack, method, path, or
	// request-id and had no headersSent guard.
	ggidmw.PanicRecovery(ggidmw.RequestID(http.HandlerFunc(h.serve))).ServeHTTP(w, r)
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request) {
	// Inject tenant context from X-Tenant-ID header
	if tenantIDStr := r.Header.Get("X-Tenant-ID"); tenantIDStr != "" {
		tenantID, err := uuid.Parse(tenantIDStr)
		if err == nil {
			tc := &ggidtenant.Context{
				TenantID:       tenantID,
				IsolationLevel: ggidtenant.IsolationShared,
			}
			r = r.WithContext(ggidtenant.WithContext(r.Context(), tc))
		}
	}
	h.mux.ServeHTTP(w, r)
}

// --- Health Check ---

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// readyz checks if the service is ready to serve requests (readiness probe).
// Returns 200 if the database connection is healthy, 503 otherwise.
func (h *Handler) readyz(w http.ResponseWriter, r *http.Request) {
	if h.pool != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := h.pool.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "error": "database unreachable"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// --- Login ---

type loginRequest struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	TenantID   string `json:"tenant_id"`
	TenantSlug string `json:"tenant_slug"`
	MFACode    string `json:"mfa_code"`
}

// resolveTenantBySlug resolves a tenant slug to a UUID via the identity client.
func (h *Handler) resolveTenantBySlug(ctx context.Context, slug string) uuid.UUID {
	ic := h.authSvc.IdentityClient()
	if ic == nil {
		return uuid.Nil
	}
	tid, err := ic.ResolveTenantBySlug(ctx, slug)
	if err != nil {
		log.Printf("tenant slug resolution failed for %q: %v", slug, err)
		return uuid.Nil
	}
	return tid
}

// verifyCredentials verifies username/password WITHOUT issuing tokens.
// Used by OAuth authorize endpoint's inline login page and the hosted
// /login page. Returns user identity info for the OAuth flow.
//
// This is the ONLY credential verification endpoint. Tokens are issued
// exclusively by the OAuth service.
// lockedSignInEvent is the audit event of a sign-in that was refused because
// the account is locked. The audit store takes three results only - success,
// failure, denied - so the event says "denied" and keeps "account_locked" as
// its reason: written with the result "locked" it could not be stored, and
// the attempt left no trace in the audit trail.
func lockedSignInEvent(tenantID uuid.UUID, username, ip string) audit.Event {
	event := audit.NewEvent("user.login", "denied", tenantID, uuid.Nil)
	event.ActorName = username
	event.IPAddress = ip
	event.Metadata = map[string]any{"reason": "account_locked"}
	return event
}

func (h *Handler) verifyCredentials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req loginRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ip := clientIP(r)
	userAgent := r.Header.Get("User-Agent")

	// Inject tenant context from body.
	if _, err := ggidtenant.FromContext(r.Context()); err != nil && req.TenantID != "" {
		if tid, perr := uuid.Parse(req.TenantID); perr == nil {
			tc := &ggidtenant.Context{
				TenantID:       tid,
				IsolationLevel: ggidtenant.IsolationShared,
			}
			r = r.WithContext(ggidtenant.WithContext(r.Context(), tc))
		}
	}
	if _, err := ggidtenant.FromContext(r.Context()); err != nil && req.TenantSlug != "" {
		if tid := h.resolveTenantBySlug(r.Context(), req.TenantSlug); tid != uuid.Nil {
			tc := &ggidtenant.Context{
				TenantID:       tid,
				IsolationLevel: ggidtenant.IsolationShared,
			}
			r = r.WithContext(ggidtenant.WithContext(r.Context(), tc))
		}
	}

	// Brute force protection.
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
		if err := h.authSvc.CheckBruteForce(r.Context(), tc.TenantID, ip, req.Username); err != nil {
			writeError(w, http.StatusTooManyRequests, "too many login attempts")
			return
		}
		if h.authSvc.IsAccountLocked(r.Context(), tc.TenantID, req.Username) {
			// (#272 R110) the locked path previously recorded nothing - a
			// lockout-period credential-stuffing campaign was invisible to
			// the attempt trail consumed by risk tooling.
			h.authSvc.RecordLoginAttempt(r.Context(), tc.TenantID.String(), "", req.Username, ip, userAgent, false, "account_locked")
			if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
				if h.auditPublisher != nil {
					h.auditPublisher.PublishAsync(lockedSignInEvent(tc.TenantID, req.Username, ip))
				}
			}
			writeJSON(w, http.StatusLocked, map[string]any{
				"error":       "account locked",
				"locked":      true,
				"retry_after": h.authSvc.LockoutDurationSeconds(),
				"recovery":    "Use 'Forgot Password' or contact your administrator.",
			})
			return
		}
	}

	userID, mfaRequired, err := h.authSvc.VerifyCredentials(r.Context(), req.Username, req.Password, ip)
	if err != nil {
		// SECURITY: ErrPasswordExpired is NOT an auth failure — the credentials
		// were valid, the password just needs rotation. Don't count as failed login
		// (which would trigger account lockout) and provide a clear error message.
		if stderrors.Is(err, service.ErrPasswordExpired) {
			// Reset failed logins since credentials are valid
			if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
				_ = h.authSvc.ResetFailedLogins(r.Context(), tc.TenantID, req.Username) // (#788 E3 R33) best-effort: a failed clear must not fail an otherwise-successful login
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"user_id":              userID,
				"must_change_password": true,
				"mfa_required":         false,
			})
			return
		}
		// The password is right; the account only awaits its verification
		// link. Say so instead of "invalid credentials", and do not count it
		// as a failed attempt towards lockout.
		if stderrors.Is(err, service.ErrEmailVerificationRequired) {
			if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
				h.authSvc.RecordLoginAttempt(r.Context(), tc.TenantID.String(), "", req.Username, ip, userAgent, false, "email_not_verified")
			}
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "email verification required",
				"code":  "email_verification_required",
			})
			return
		}
		// The address has used up its sign-ins for this minute and the password
		// was never checked. That is neither a wrong password nor a failed
		// sign-in of the account: it is said plainly and not counted towards
		// lockout.
		if stderrors.Is(err, service.ErrRateLimited) {
			if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
				h.authSvc.RecordLoginAttempt(r.Context(), tc.TenantID.String(), "", req.Username, ip, userAgent, false, "rate_limited")
			}
			w.Header().Set("Retry-After", "60")
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":       "too many login attempts",
				"code":        "rate_limited",
				"retry_after": 60,
			})
			return
		}
		// The limiter itself could not be read, so nothing was checked. The
		// sign-in does not go through - it cannot be judged - and the account is
		// not charged for it.
		if stderrors.Is(err, service.ErrRateLimitUnavailable) {
			slog.Error("sign-in: the limiter could not be read", "error", err)
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error":       "sign-in temporarily unavailable",
				"code":        "temporarily_unavailable",
				"retry_after": 5,
			})
			return
		}
		if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
			// (#502 R290) brute-force counters were silently lost on store
			// failure - at minimum surface it for alerting.
			if rerr := h.authSvc.RecordFailedLogin(r.Context(), tc.TenantID, req.Username); rerr != nil {
				slog.Error("RecordFailedLogin failed - brute-force counter not incremented", "error", rerr)
			}
		}
		attTenant, _ := ggidtenant.FromContext(r.Context()) // best-effort: unknown user => ""
		attTenantID := ""
		if attTenant != nil {
			attTenantID = attTenant.TenantID.String()
		}
		h.authSvc.RecordLoginAttempt(r.Context(), attTenantID, "", req.Username, ip, userAgent, false, err.Error())
		// Provide remaining attempts for better UX
		remaining := h.authSvc.MaxLoginAttempts()
		if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
			remaining = h.authSvc.RemainingLoginAttempts(r.Context(), tc.TenantID, req.Username)
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":              "invalid credentials",
			"remaining_attempts": remaining,
			"max_attempts":       h.authSvc.MaxLoginAttempts(),
		})
		return
	}

	// Reset failed login counter on credential success.
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
		_ = h.authSvc.ResetFailedLogins(r.Context(), tc.TenantID, req.Username) // (#788 E3 R33) best-effort on the login path
	}
	// (#272 R110 sa-163 follow-up) the success attempt record is DEFERRED
	// until after MFA resolution: the trail is a Redis ZADD (append, not
	// upsert), so recording success here and a corrective false entry
	// later left BOTH in the trail for 30 days - a 403-rejected login
	// counted as one success AND one failure by any success-tallying
	// consumer.

	// If MFA is required, the code MUST be provided - hard fail otherwise.
	// BUG FIX: Previously, missing code returned success with mfa_required=true (soft fail),
	// allowing attackers to proceed without MFA.
	if mfaRequired {
		if req.MFACode == "" {
			mfaTenant, _ := ggidtenant.FromContext(r.Context())
			mfaTenantID := ""
			if mfaTenant != nil {
				mfaTenantID = mfaTenant.TenantID.String()
			}
			h.authSvc.RecordLoginAttempt(r.Context(), mfaTenantID, "", req.Username, ip, userAgent, false, "mfa_required")
			writeError(w, http.StatusForbidden, "MFA required")
			return
		}
		// Verify the provided MFA code
		if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
			if err := h.authSvc.MFAService().VerifyUserCode(r.Context(), tc.TenantID, userID, req.MFACode); err != nil {
				// SECURITY: record failed MFA attempt for brute-force protection.
				// (#502 R290) same surfacing as the login path.
				if rerr := h.authSvc.RecordFailedLogin(r.Context(), tc.TenantID, req.Username); rerr != nil {
					slog.Error("RecordFailedLogin (MFA) failed - brute-force counter not incremented", "error", rerr)
				}
				// (#272 R110) also write the attempt trail (was counter-only
				// - MFA brute-force never appeared in login attempts).
				mfaTenant2, _ := ggidtenant.FromContext(r.Context())
				mfaTenant2ID := ""
				if mfaTenant2 != nil {
					mfaTenant2ID = mfaTenant2.TenantID.String()
				}
				h.authSvc.RecordLoginAttempt(r.Context(), mfaTenant2ID, "", req.Username, ip, userAgent, false, "mfa_failed")
				writeError(w, http.StatusUnauthorized, "invalid MFA code")
				return
			}
			mfaRequired = false // MFA verified
		}
	}

	// (#272 R110) full success (credentials + MFA resolved) - recorded
	// exactly once, after all rejection paths have returned.
	successTenant, _ := ggidtenant.FromContext(r.Context())
	successTenantID := ""
	if successTenant != nil {
		successTenantID = successTenant.TenantID.String()
	}
	var successUserID string
	if userID != uuid.Nil {
		successUserID = userID.String()
	}
	h.authSvc.RecordLoginAttempt(r.Context(), successTenantID, successUserID, req.Username, ip, userAgent, true, "")

	// Audit.
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
		event := audit.NewEvent("user.verify", "success", tc.TenantID, userID)
		event.ActorName = req.Username
		event.IPAddress = ip
		event.UserAgent = userAgent
		if h.auditPublisher != nil {
			h.auditPublisher.PublishAsync(event)
		}

		// Issue a one-time auth_ticket so the OAuth authorization-code flow can
		// continue. The login page redirects back to /oauth/authorize with the
		// ticket; the OAuth server verifies it via VerifyAuthTicket (single-use,
		// 30s TTL). Best-effort: if Redis is unavailable the ticket is omitted
		// and the login page falls back to the legacy user_id param (rejected
		// by the OAuth server → login page re-rendered, no security impact).
		resp := map[string]any{
			"user_id":      userID.String(),
			"tenant_id":    tc.TenantID.String(),
			"username":     req.Username,
			"mfa_required": mfaRequired,
		}
		if ticket, terr := h.issueAuthTicket(r.Context(), tc.TenantID, userID, nil); terr == nil {
			resp["auth_ticket"] = ticket
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeError(w, http.StatusBadRequest, "tenant context required")
}

type registerRequest struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Password string `json:"password"`
	TenantID string `json:"tenant_id"`
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.writeErrorT(w, r, http.StatusMethodNotAllowed, "error.method_not_allowed")
		return
	}

	var req registerRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeErrorT(w, r, http.StatusBadRequest, "error.invalid_request_body")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		// Fallback: accept tenant_id from JSON body for public endpoints (no JWT)
		if req.TenantID != "" {
			tid, perr := uuid.Parse(req.TenantID)
			if perr != nil {
				h.writeErrorT(w, r, http.StatusBadRequest, "error.invalid_tenant_id")
				return
			}
			tc = &ggidtenant.Context{
				TenantID:       tid,
				IsolationLevel: ggidtenant.IsolationShared,
			}
			r = r.WithContext(ggidtenant.WithContext(r.Context(), tc))
		} else {
			h.writeErrorT(w, r, http.StatusBadRequest, "error.missing_tenant_context")
			return
		}
	}
	// (#599 R34) the tenant above is client-controllable on this public
	// endpoint (gateway header promotion or the body fallback) and
	// users.tenant_id has NO FK constraint - an anonymous caller could
	// self-register into ANY parseable tenant UUID. Real boundary: the
	// tenant must exist and be active. Fail-closed when verification is
	// unavailable.
	if h.pool == nil {
		h.writeErrorT(w, r, http.StatusServiceUnavailable, "error.service_unavailable")
		return
	}
	var tenantActive bool
	if qerr := h.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM tenants WHERE id = $1 AND status = 'active')`, tc.TenantID).Scan(&tenantActive); qerr != nil || !tenantActive {
		h.writeErrorT(w, r, http.StatusForbidden, "error.invalid_tenant")
		return
	}

	// Per-tenant self-registration switch (KB-270). Until now the admin flag
	// had NO consumer on this public endpoint - "registration disabled" changed
	// nothing. Fail closed: no store / no row / lookup error / disabled => 403.
	regCfg := h.selfRegistrationConfig(r.Context(), tc.TenantID.String())
	if regCfg == nil {
		writeError(w, http.StatusForbidden, "registration is disabled for this tenant")
		return
	}

	userID := uuid.New()

	// Validate email format before creating any records.
	if _, err := mail.ParseAddress(req.Email); err != nil {
		h.writeErrorT(w, r, http.StatusBadRequest, "error.invalid_email")
		return
	}
	// (#346 R161) mail.ParseAddress is RFC 6532 and accepts non-ASCII that
	// renders pixel-identical to ASCII (U+00AD soft hyphen, Cyrillic
	// homoglyphs). lower() uniqueness is byte-equivalence for non-ASCII, so
	// a homoglyph twin of any existing email registers cleanly and the admin
	// cannot visually distinguish it. Reject non-ASCII outright (mirrors the
	// username whitelist below); IDN domains arrive punycode-encoded anyway.
	for _, c := range req.Email {
		if c > 0x7F {
			h.writeErrorT(w, r, http.StatusBadRequest, "error.invalid_email")
			return
		}
	}
	// Tenant email-domain allowlist (empty list = any domain).
	if !regCfg.IsDomainAllowed(req.Email) {
		writeError(w, http.StatusForbidden, "email domain is not allowed for self-registration")
		return
	}

	// P1: Username validation — consistent with registration_handler.go.
	// Reject leading/trailing special chars, enforce allowed charset.
	if len(req.Username) < 3 || len(req.Username) > 64 {
		h.writeErrorT(w, r, http.StatusBadRequest, "error.username_length")
		return
	}
	firstChar := req.Username[0]
	lastChar := req.Username[len(req.Username)-1]
	if firstChar == '.' || firstChar == '-' || firstChar == '_' ||
		lastChar == '.' || lastChar == '-' || lastChar == '_' {
		h.writeErrorT(w, r, http.StatusBadRequest, "error.username_invalid_chars")
		return
	}
	for _, c := range req.Username {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.') {
			h.writeErrorT(w, r, http.StatusBadRequest, "error.username_invalid_chars")
			return
		}
	}

	// KB-082: Password strength gate — reject weak passwords (score < 2).
	if ok, _ := checkPasswordStrengthGate(req.Password); !ok {
		writeError(w, http.StatusBadRequest, "password too weak")
		return
	}

	// Validate against the configured password policy BEFORE creating any
	// records — otherwise a policy rejection leaves an orphaned user behind.
	if ps := h.authSvc.GetPasswordService(); ps != nil {
		if err := ps.Validate(req.Password); err != nil {
			writeAuthError(w, err)
			return
		}
	}

	// Create user in Identity Service
	// An account that has to verify its email needs a way to receive the
	// link. Refuse before anything is created when nothing can deliver it:
	// an account made now could never be unlocked.
	if h.authSvc.RequireEmailVerification() && !h.authSvc.EmailDeliveryAvailable() {
		writeError(w, http.StatusServiceUnavailable, "email delivery is not configured")
		return
	}
	user, err := h.authSvc.IdentityClient().CreateUserFromSocial(r.Context(), tc.TenantID, req.Username, req.Email, req.Username, "local", userID.String(), nil)
	if err != nil {
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "duplicate") || strings.Contains(errStr, "already exists") ||
			strings.Contains(errStr, "unique") || strings.Contains(errStr, "409") {
			h.writeErrorT(w, r, http.StatusConflict, "error.credential_already_exists")
			return
		}
		log.Printf("register create user error: %v", err)
		writeError(w, http.StatusInternalServerError, "failed to create user")
		return
	}
	if user != nil {
		userID = user.ID
	}
	if err := h.authSvc.Register(r.Context(), tc.TenantID, userID, req.Username, req.Password); err != nil {
		writeAuthError(w, err)
		return
	}

	// Audit: user registration
	h.publishAuditEvent("user.register", "success", tc.TenantID, uuid.Nil)

	resp := map[string]string{"user_id": userID.String()}
	if h.authSvc.RequireEmailVerification() {
		// The account cannot sign in until the link it is mailed is opened.
		// The mail goes out in the background; the token is issued here, while
		// the request still lives.
		if _, err := h.authSvc.SendVerificationEmail(r.Context(), tc.TenantID, userID, req.Email); err != nil {
			log.Printf("register: verification email not sent for %s: %v", userID, err)
		} else {
			resp["email_verification_required"] = "true"
		}
	}
	writeJSON(w, http.StatusCreated, resp)
}

// --- Logout ---

type logoutRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// logout terminates the caller's session. (#175 R71) Two accepted forms:
//   - Bearer access token in the Authorization header (preferred): the jti is
//     resolved to its session, the session is revoked ONLY if it is owned by
//     the token's verified (tenant, user) claims, the refresh-token family is
//     revoked, and the jti is blocklisted for the gateway CAE check.
//   - refresh_token in the JSON body (legacy clients): revokes that family.
//
// Without either, the request is rejected: an anonymous body-less POST must
// never be able to revoke anything.
func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Identity from the verified JWT only (r215/r245/r246 convention).
	var bearerJTI, bearerSub, bearerTenant string
	var bearerExp time.Time
	if raw := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); raw != "" && raw != r.Header.Get("Authorization") {
		claims := jwt.MapClaims{}
		if _, perr := jwt.ParseWithClaims(raw, claims, func(tok *jwt.Token) (any, error) {
			if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
				return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
			}
			return h.authSvc.PublicKey(), nil
		}); perr == nil {
			bearerJTI, _ = claims["jti"].(string)
			bearerSub, _ = claims["sub"].(string)
			bearerTenant, _ = claims["tenant_id"].(string)
			if exp, ok := claims["exp"].(float64); ok {
				bearerExp = time.Unix(int64(exp), 0)
			}
		} else {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
	}

	var req logoutRequest
	if r.Body != nil && r.ContentLength != 0 {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		// Body is optional; a decode error on a present body is a client error.
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}

	if bearerJTI == "" && req.RefreshToken == "" {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}

	tenantID := uuid.Nil
	userID := uuid.Nil
	if bearerJTI != "" {
		var err error
		if bearerTenant != "" {
			tenantID, err = uuid.Parse(bearerTenant)
		}
		if tenantID == uuid.Nil {
			if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
				tenantID = tc.TenantID
			}
		}
		if bearerSub != "" {
			userID, err = uuid.Parse(bearerSub)
		}
		if err != nil || tenantID == uuid.Nil || userID == uuid.Nil {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		if err := h.authSvc.LogoutByJTI(r.Context(), bearerJTI, userID, tenantID, bearerExp); err != nil {
			writeError(w, http.StatusInternalServerError, "logout failed")
			return
		}
	}
	if req.RefreshToken != "" {
		if err := h.authSvc.Logout(r.Context(), req.RefreshToken); err != nil {
			writeError(w, http.StatusInternalServerError, "logout failed")
			return
		}
	}

	// Audit: logout
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
		h.publishAuditEvent("user.logout", "success", tc.TenantID, uuid.Nil)
	} else if tenantID != uuid.Nil {
		h.publishAuditEvent("user.logout", "success", tenantID, userID)
	}

	writeJSON(w, http.StatusOK, map[string]bool{"logged_out": true})
}

// --- Refresh ---

// --- Password Flows ---

type forgotPasswordRequest struct {
	Email    string `json:"email"`
	TenantID string `json:"tenant_id"`
}

func (h *Handler) forgotPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req forgotPasswordRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		// Fallback: inject tenant context from body for public endpoints (no JWT)
		if req.TenantID != "" {
			if tid, perr := uuid.Parse(req.TenantID); perr == nil {
				tc = &ggidtenant.Context{
					TenantID:       tid,
					IsolationLevel: ggidtenant.IsolationShared,
				}
				r = r.WithContext(ggidtenant.WithContext(r.Context(), tc))
			} else {
				writeError(w, http.StatusBadRequest, "invalid tenant_id")
				return
			}
		} else {
			writeError(w, http.StatusBadRequest, "missing tenant context")
			return
		}
	}

	// (#316 R131) validate BEFORE any lookup: a malformed/oversized email
	// is rejected pre-lookup (no enumeration oracle - the lookup never
	// ran); everything past validation keeps the unified 200. Previously
	// ~1MB arbitrary strings flowed into pgx params, the identity RPC, and
	// the SMTP envelope on this unauthenticated endpoint.
	if len(req.Email) == 0 || len(req.Email) > 320 {
		writeError(w, http.StatusBadRequest, "invalid email")
		return
	}
	if _, merr := mail.ParseAddress(req.Email); merr != nil {
		writeError(w, http.StatusBadRequest, "invalid email")
		return
	}

	// Always return 200 to prevent email enumeration
	_ = h.authSvc.ForgotPassword(r.Context(), tc.TenantID, req.Email)
	// Always return success to prevent email enumeration
	writeJSON(w, http.StatusOK, map[string]bool{"reset_initiated": true})
}

type resetPasswordRequest struct {
	Token       string `json:"token"`
	NewPassword string `json:"new_password"`
}

func (h *Handler) resetPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req resetPasswordRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := h.authSvc.ResetPassword(r.Context(), req.Token, req.NewPassword); err != nil {
		writeAuthError(w, err)
		return
	}

	// Audit: password reset
	if tc, err := ggidtenant.FromContext(r.Context()); err == nil {
		h.publishAuditEvent("user.password.reset", "success", tc.TenantID, uuid.Nil)
	}

	writeJSON(w, http.StatusOK, map[string]bool{"password_reset": true})
}

type changePasswordRequest struct {
	UserID      string `json:"user_id"`
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
	// CurrentPassword is an alias for OldPassword (used by frontend)
	CurrentPassword string `json:"current_password"`
}

func (h *Handler) changePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req changePasswordRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Get tenant from context or fall back to X-Tenant-ID header.
	// (#925 R47) a malformed fallback tenant used to be swallowed (parse
	// error dropped, uuid.Nil downstream); reject it explicitly.
	tenantID := uuid.Nil
	tc, err := ggidtenant.FromContext(r.Context())
	if err == nil {
		tenantID = tc.TenantID
	} else if tidStr := r.Header.Get("X-Tenant-ID"); tidStr != "" {
		var terr error
		tenantID, terr = uuid.Parse(tidStr)
		if terr != nil {
			writeError(w, http.StatusBadRequest, "invalid tenant id")
			return
		}
	}

	// (#925 R47) X-User-ID used to be the UNCONDITIONAL first source - on
	// the direct-port face a caller fully controlled the target user. The
	// header is gateway-injected convenience only, so trust order is now
	// body user_id first, JWT sub last; gateway traffic carries the Bearer
	// JWT (sub available) and no internal caller uses header-only identity
	// for password change (sa-62 verified).
	var userID uuid.UUID
	if req.UserID != "" {
		userID, err = uuid.Parse(req.UserID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
	} else {
		// Extract from JWT sub claim
		authHeader := r.Header.Get("Authorization")
		tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
		claims := jwt.MapClaims{}
		_, err := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
			if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
				return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
			}
			return h.authSvc.PublicKey(), nil
		})
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		sub, _ := claims["sub"].(string)
		userID, err = uuid.Parse(sub)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid user_id in token")
			return
		}
	}

	// KB-082: Password strength gate — reject weak new passwords (score < 2).
	if ok, msg := checkPasswordStrengthGate(req.NewPassword); !ok {
		writeError(w, http.StatusBadRequest, "new password too weak: "+msg)
		return
	}

	oldPw := req.OldPassword
	if oldPw == "" {
		oldPw = req.CurrentPassword
	}
	if err := h.authSvc.ChangePassword(r.Context(), tenantID, userID, oldPw, req.NewPassword); err != nil {
		writeAuthError(w, err)
		return
	}

	// Invalidate all other sessions (password change = security-critical event).
	h.TriggerInvalidation(tenantID, userID, InvReasonPasswordChange, "")

	// Audit: password change
	h.publishAuditEvent("user.password.change", "success", tenantID, userID)

	writeJSON(w, http.StatusOK, map[string]bool{"password_changed": true})
}

// --- Sessions ---

func (h *Handler) handleSessions(w http.ResponseWriter, r *http.Request) {
	// (#925 R48) Identity comes from the verified JWT only (r215/r245/r246
	// convention: X-User-ID alone is not identity). The header used to win
	// unconditionally, so a direct-port caller could list or revoke sessions
	// as any user. Tenant: context middleware first, then the token claim.
	claims := jwt.MapClaims{}
	if _, perr := jwt.ParseWithClaims(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), claims, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	}); perr != nil {
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	userStr, uok := claims["sub"].(string)
	if !uok || userStr == "" {
		writeError(w, http.StatusBadRequest, "user_id is required")
		return
	}
	userID, err := uuid.Parse(userStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}
	tenantID := uuid.Nil
	if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
		tenantID = tc.TenantID
	} else if tid, tok := claims["tenant_id"].(string); tok && tid != "" {
		tenantID, err = uuid.Parse(tid)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid tenant id")
			return
		}
	}
	if tenantID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "tenant id is required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		sessions, err := h.authSvc.ListSessions(r.Context(), tenantID, userID)
		if err != nil {
			// (#863 R64) a DB failure answered 200 + empty list - an admin
			// would trust "no active sessions" exactly when the store is
			// broken (#852 drop=success shape; the slog below never reached
			// the operator reading the response).
			slog.Error("handleSessions: ListSessions error", "user_id", userID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to list sessions")
			return
		}
		// Resolve username from identity service
		username := ""
		if ic := h.authSvc.IdentityClient(); ic != nil {
			if u, err := ic.GetUserByID(r.Context(), tenantID, userID); err == nil && u != nil {
				username = u.Username
			}
		}
		if username == "" {
			username = userID.String()[:8] // fallback to UUID prefix
		}

		// Enrich sessions with username for display
		enriched := make([]map[string]any, 0, len(sessions))
		for _, s := range sessions {
			entry := map[string]any{
				"id":         s.ID,
				"user_id":    s.UserID,
				"username":   username,
				"ip_address": s.IPAddress,
				"user_agent": s.UserAgent,
				"device":     parseDeviceInfo(s.UserAgent),
				"browser":    s.DeviceInfo["browser"],
				"os":         s.DeviceInfo["os"],
				"expires_at": s.ExpiresAt,
				"created_at": s.CreatedAt,
				"revoked":    s.RevokedAt != nil,
			}
			enriched = append(enriched, entry)
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": enriched, "total": len(enriched)})

	case http.MethodDelete:
		// (#925 R48) TrimPrefix: the fixed-offset slice panicked on the
		// exact /sessions path (len 22 < prefix len 23) - an authenticated
		// DELETE there crashed the handler instead of 404ing.
		sessionIDStr := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/sessions/")
		// (#425 R219) mirror the #423 reevaluate contract: unknown or
		// multi-segment sub-paths under /sessions/ are routing errors
		// (404), not validation errors; a valid UUID still 404s later if
		// the session does not exist.
		if sessionIDStr == "" || strings.Contains(sessionIDStr, "/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		sessionID, err := uuid.Parse(sessionIDStr)
		if err != nil {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		// SECURITY (#925 R48): scope comes from the verified identity parsed
		// above (JWT sub + tenant). The X-Tenant-ID/X-User-ID headers re-read
		// here were forgeable on the direct port.
		if err := h.authSvc.RevokeSessionScoped(r.Context(), sessionID, tenantID.String(), userID.String()); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to revoke session")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- MFA ---

type mfaSetupRequest struct {
	UserID     string `json:"user_id"`
	DeviceName string `json:"device_name"`
}

func (h *Handler) mfaSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req mfaSetupRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// (#310 R127 sa-230 D3) mfa_devices.name is VARCHAR(100) - reject at the
	// edge with a 400 instead of surfacing a 500 from the DB constraint.
	if len(req.DeviceName) > 100 {
		writeError(w, http.StatusBadRequest, "device_name too long (max 100)")
		return
	}

	// SECURITY: Always extract user_id from JWT. Never trust request body user_id.
	authHeader := r.Header.Get("Authorization")
	tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	})
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	jwtUserID, _ := claims["sub"].(string)
	// Reject if body provides a different user_id than the authenticated JWT subject.
	if req.UserID != "" && req.UserID != jwtUserID {
		slog.Error("MFA setup IDOR attempt: body user_id does not match JWT subject",
			"body_user_id", req.UserID, "jwt_sub", jwtUserID)
		writeError(w, http.StatusForbidden, "user_id does not match authenticated identity")
		return
	}
	req.UserID = jwtUserID

	user, err := uuid.Parse(req.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// SECURITY: Ensure tenant context matches the authenticated user's tenant.
	resp, err := h.authSvc.MFAService().SetupMFA(r.Context(), user, req.DeviceName)
	if err != nil {
		log.Printf("MFA setup error for user %s: %v", req.UserID, err)
		writeInternalError(w, "auth handler", err)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

type mfaVerifyRequest struct {
	DeviceID string `json:"device_id"`
	Code     string `json:"code"`
}

func (h *Handler) mfaVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: Require JWT authentication to prevent IDOR.
	authHeader := r.Header.Get("Authorization")
	tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
	claims := jwt.MapClaims{}
	_, parseErr := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (any, error) {
		return h.authSvc.PublicKey(), nil
	})
	if parseErr != nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	authUserID, _ := claims["sub"].(string)
	if authUserID == "" {
		writeError(w, http.StatusUnauthorized, "invalid token: missing subject")
		return
	}

	var req mfaVerifyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	deviceID, err := uuid.Parse(req.DeviceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device_id")
		return
	}

	// SECURITY: Verify device ownership before allowing MFA verification.
	// (#979 R66) subjectUUID is the JWT-verified identity for the whole
	// handler — the first-enrollment invalidation below reuses it instead of
	// re-deriving identity from the client-forgeable X-User-ID header.
	subjectUUID := uuid.MustParse(authUserID)
	devices, _ := h.authSvc.MFAService().ListDevices(r.Context(), subjectUUID)
	owned := false
	for _, d := range devices {
		if d.ID == deviceID {
			owned = true
			break
		}
	}
	if !owned {
		writeError(w, http.StatusForbidden, "device does not belong to authenticated user")
		return
	}

	wasFirstEnrollment, err := h.authSvc.MFAService().VerifyMFA(r.Context(), deviceID, req.Code)
	if err != nil {
		if stderrors.Is(err, service.ErrInvalidMFACode) {
			writeError(w, http.StatusUnauthorized, "invalid MFA code")
			return
		}
		writeInternalError(w, "auth handler", err)
		return
	}

	// On first MFA enrollment, invalidate all non-MFA sessions.
	// Sessions created before MFA was active are less secure and should be re-authenticated.
	if wasFirstEnrollment {
		tc, terr := ggidtenant.FromContext(r.Context())
		if terr == nil {
			// SECURITY (#979 R66): invalidate using the JWT-verified subjectUUID
			// from the ownership check above. The previous block re-derived
			// identity from the client-forgeable X-User-ID header FIRST (its
			// comment claimed the opposite), so on a direct-to-auth deployment
			// a first-enroller could trigger session invalidation for an
			// arbitrary forged user UUID.
			h.TriggerInvalidation(tc.TenantID, subjectUUID, InvReasonMFAEnrollment, "")
		}
	}

	writeJSON(w, http.StatusOK, map[string]bool{"verified": true})
}

type mfaDisableRequest struct {
	DeviceID string `json:"device_id"`
	Password string `json:"password"` // KB-269: re-auth required to remove MFA
}

func (h *Handler) mfaDisable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req mfaDisableRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// KB-269: Require password re-authentication before removing MFA device.
	// Prevents attackers from removing MFA if they obtain a valid token.
	if req.Password == "" {
		writeError(w, http.StatusBadRequest, "password is required to remove MFA")
		return
	}

	// Verify password against stored credentials
	userID := r.Header.Get("X-User-ID")
	if userID == "" {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}

	// Re-authenticate: lookup credential and verify password.
	// (#215 R84) bind users.id natively - the old u.id::text = $1 column-side
	// cast defeated every index (full users+credentials scan per request).
	verified := false
	if userUUID, perr := uuid.Parse(userID); perr == nil && h.pool != nil {
		var storedHash string
		err := h.pool.QueryRow(r.Context(),
			`SELECT c.secret FROM credentials c
		 JOIN users u ON u.id = $1 AND u.tenant_id = c.tenant_id
		 WHERE c.identifier = u.username AND c.type = 'password' AND c.enabled = true`,
			userUUID).Scan(&storedHash)
		if err == nil && storedHash != "" {
			match, _ := crypto.VerifyPassword(req.Password, storedHash)
			verified = match
		}
	}
	if !verified {
		slog.Error("MFA disable: re-auth failed", "user_id", userID)
		writeError(w, http.StatusUnauthorized, "password verification failed")
		return
	}

	deviceID, err := uuid.Parse(req.DeviceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid device_id")
		return
	}

	// SECURITY: Verify device ownership before disabling.
	// The authenticated user (re-authenticated via password) must own the device.
	ownerUUID, err := uuid.Parse(userID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}
	devices, err := h.authSvc.MFAService().ListDevices(r.Context(), ownerUUID)
	if err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}
	deviceOwned := false
	for _, d := range devices {
		if d.ID == deviceID {
			deviceOwned = true
			break
		}
	}
	if !deviceOwned {
		slog.Error("MFA disable: device does not belong to authenticated user",
			"user_id", userID, "device_id", req.DeviceID)
		writeError(w, http.StatusForbidden, "device does not belong to authenticated user")
		return
	}

	if err := h.authSvc.MFAService().DisableMFA(r.Context(), deviceID); err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	// Audit: MFA removed
	slog.Info("MFA device disabled (re-auth verified)", "user_id", userID, "device_id", req.DeviceID)

	writeJSON(w, http.StatusOK, map[string]bool{"disabled": true})
}

// handleAccountDeletion lets a signed-in user delete their own account.
// POST /api/v1/auth/account/delete
// Body: {"password": "...", "confirm": "DELETE"} - or, for an account that
// has no password because a social sign-in made it,
// {"apple_code": "...", "client_id": "...", "confirm": "DELETE"} (see
// proveAccountDeletionWithApple). An anonymous device user (R279) has neither
// a password nor a provider identity: for it {"confirm": "DELETE"} with the
// bearer alone is the whole request (accountIsAnonymous). Every other rule is
// the same for it.
// The person's Sign in with Apple authorization is taken back once the account
// is deleted, when the request carried what does it
// (revokeSocialGrantAfterDeletion): the refresh token of the proof's
// exchange, or of an apple_code sent beside the password.
// Revokes every outstanding access and refresh token, revokes all sessions,
// disables the credentials and soft-deletes the user. The soft delete is the
// final state: no job purges or anonymizes the row afterwards, so the
// account can no longer sign in but its other profile fields are retained.
// What let it sign in goes with it: credentials, sessions, tokens, MFA, and -
// as of r266 - its social sign-in identities. Whoever deleted an account and
// signs in with Apple again is asked to create a new one, as the first time;
// the identity used to keep naming the deleted account and signed straight
// back into it. The account gives up its address and its name as well
// (releaseUserHandles), which it used to keep: creating that new one was then
// refused with email_taken.
// accountDeletionSQL holds the statements of handleAccountDeletion. They are
// named so that a test can check every column they reference against the
// schema the migrations create: two of them named columns that do not exist
// (oidc_refresh_tokens.revoked_at, password_history.tenant_id) and failed on
// every deletion, silently, behind a logged error.
var accountDeletionSQL = struct {
	softDeleteUser     string
	revokeSessions     string
	disableCredentials string
	// releaseCredentialIdentifiers gives up the account's username where the
	// credentials table holds it. That table's unique key is (tenant_id,
	// identifier, type), so a disabled row still named like the account would
	// refuse a later account of the same name its password. It runs after
	// disableCredentials, which finds the rows by that name, and before
	// releaseUserHandles replaces the name.
	releaseCredentialIdentifiers string
	revokeRefreshTokens          string
	revokeOIDCRefresh            string
	purgePasswordHistory         string
	// purgeExternalIdentities removes the social sign-in identities of the
	// account (Apple, Google, ...). user_external_identities has no tenant
	// column either; the rows are matched by user id alone, for the reason
	// above. Its unique constraint is on (provider, external_id), so the row
	// has to go for the person to sign in with that identity again.
	purgeExternalIdentities string
	purgeBackupCodes        string
	purgeMFADevices         string
	// purgePasskeys removes the account's passkeys. webauthn_credentials keeps
	// them by user id and nothing cascades to it, so a deleted account kept
	// its passkeys, and one of them signed the deleted account in again - a
	// thing its password could no longer do. The passkey login asks the
	// account rule as well (AuthService.AccountMaySignIn); this keeps a deleted
	// account from carrying a sign-in credential it can never use again.
	purgePasskeys string
	// purgeEmails removes the account's addresses from user_emails, whose unique
	// key on email would refuse the address to a new account. The table has no
	// tenant column either; the rows are matched by user id alone, for the
	// reason above.
	purgeEmails string
	// releaseUserHandles gives up the email address and the username of the
	// deleted account. Both are unique in a tenant, and a deleted account kept
	// them: signing in again with the same provider identity reached the account
	// choice, and creating an account was refused with email_taken. In their
	// place goes a value that names the account's own id: it collides with
	// nobody, and the address is undeliverable (.invalid is reserved for that,
	// RFC 2606). The account stays deleted; what is made later is a new one.
	// It is the last statement: an earlier one still reads the username.
	releaseUserHandles string
	// releaseAnonymousDevice gives up the device of a deleted anonymous device
	// user (R279). One anonymous user per (tenant, device) is the index
	// users_tenant_anonymous_device_uk, and the row keeps is_anonymous: with
	// the device still named, the device could never start another anonymous
	// session. Runs after releaseUserHandles, for an anonymous account only.
	releaseAnonymousDevice string
}{
	softDeleteUser:               `UPDATE users SET deleted_at = NOW(), status = 'deleted' WHERE id::text = $1 AND tenant_id::text = $2 AND deleted_at IS NULL`,
	revokeSessions:               `UPDATE sessions SET revoked_at = NOW() WHERE user_id::text = $1 AND tenant_id::text = $2 AND revoked_at IS NULL`,
	disableCredentials:           `UPDATE credentials SET enabled = false WHERE identifier = (SELECT username FROM users WHERE id::text = $1 AND tenant_id::text = $2) AND tenant_id::text = $2`,
	releaseCredentialIdentifiers: `UPDATE credentials SET identifier = 'deleted-' || replace(user_id::text, '-', '') WHERE tenant_id::text = $2 AND user_id::text = $1 AND identifier = (SELECT username FROM users WHERE id::text = $1 AND tenant_id::text = $2)`,
	revokeRefreshTokens:          `UPDATE refresh_tokens SET revoked_at = NOW() WHERE user_id::text = $1 AND tenant_id::text = $2 AND revoked_at IS NULL`,
	revokeOIDCRefresh:            `UPDATE oidc_refresh_tokens SET revoked = true, used = true WHERE user_id::text = $1 AND tenant_id::text = $2 AND revoked = false`,
	// password_history has no tenant column, so the rows are matched by user
	// id alone: the user's row was soft-deleted above, scoped to the tenant,
	// and a user id belongs to exactly one tenant.
	purgePasswordHistory:    `DELETE FROM password_history WHERE user_id::text = $1`,
	purgeExternalIdentities: `DELETE FROM user_external_identities WHERE user_id::text = $1`,
	purgeBackupCodes:        `DELETE FROM backup_codes WHERE user_id = $1 AND tenant_id = $2`,
	purgeMFADevices:         `DELETE FROM mfa_devices WHERE user_id = $1 AND tenant_id = $2`,
	purgePasskeys:           `DELETE FROM webauthn_credentials WHERE user_id = $1 AND tenant_id = $2`,
	purgeEmails:             `DELETE FROM user_emails WHERE user_id::text = $1`,
	releaseUserHandles:      `UPDATE users SET email = 'deleted+' || replace(id::text, '-', '') || '@deleted.invalid', username = 'deleted-' || replace(id::text, '-', ''), email_verified = false, primary_email_id = NULL WHERE id::text = $1 AND tenant_id::text = $2 AND deleted_at IS NOT NULL`,
	releaseAnonymousDevice:  `UPDATE users SET anonymous_device_id = NULL WHERE id::text = $1 AND tenant_id::text = $2 AND deleted_at IS NOT NULL`,
}

func (h *Handler) handleAccountDeletion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Password  string `json:"password"`
		AppleCode string `json:"apple_code"`
		ClientID  string `json:"client_id"`
		Confirm   string `json:"confirm"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Confirm != "DELETE" {
		writeDeletionError(w, http.StatusBadRequest, "invalid_request", "confirmation text must be 'DELETE'")
		return
	}

	userID := r.Header.Get("X-User-ID")
	if userID == "" {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}

	// The person deleting the account proves they are its owner. A password
	// is the ordinary proof. An account that has none - a social sign-in
	// made it - is proven by signing in to the provider once more, on this
	// request (proveAccountDeletionWithApple). An anonymous device user (R279)
	// has neither: no password, no provider identity; what the gateway checked
	// of its session is the proof, so the bearer alone is accepted - for that
	// account and no other (accountIsAnonymous).
	req.AppleCode = strings.TrimSpace(req.AppleCode)
	anonymous := false
	if req.Password == "" && req.AppleCode == "" {
		tenantIDStr := r.Header.Get("X-Tenant-ID")
		if tenantIDStr == "" || !h.accountIsAnonymous(r.Context(), userID, tenantIDStr) {
			writeDeletionError(w, http.StatusBadRequest, "reauth_required", "password or apple_code is required")
			return
		}
		anonymous = true
	}

	if req.Password != "" {
		verified, notSet := h.proveAccountDeletionWithPassword(r.Context(), userID, req.Password)
		if notSet {
			// No password can prove this account: the person is not sent
			// back to type another, the client proves with the sign-in
			// provider instead (proveAccountDeletionWithApple).
			writeDeletionError(w, http.StatusBadRequest, "password_not_set", "this account has no password; prove ownership with its sign-in provider")
			return
		}
		if !verified {
			slog.Error("Account deletion: password verification failed", "user_id", userID)
			writeDeletionError(w, http.StatusUnauthorized, "password_verification_failed", "password verification failed")
			return
		}
	}

	// SECURITY: Extract tenant from JWT-validated header, not just X-User-ID.
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	if tenantIDStr == "" {
		writeError(w, http.StatusForbidden, "tenant context required")
		return
	}

	// What the proof holds of the person's Sign in with Apple authorization
	// (nil without an apple_code): it says what the deletion still has to do
	// once the account is gone, and goes no further.
	var grant *appleDeletionGrant
	if req.AppleCode != "" {
		var err error
		grant, err = h.proveAccountDeletionWithApple(r.Context(), appleDeletionProof{
			UserID: userID, TenantID: tenantIDStr, ClientID: req.ClientID, Code: req.AppleCode,
		})
		var proof *accountDeletionProofError
		switch {
		case stderrors.As(err, &proof):
			// The person was not established: nothing was exchanged that a
			// retry would make any better, except by proving again.
			slog.Warn("Account deletion: the sign-in proof did not establish the owner",
				"user_id", userID, "code", proof.Code)
			writeDeletionError(w, proof.Status, proof.Code, proof.Message)
			return
		case err != nil:
			slog.Error("Account deletion: sign-in proof failed", "user_id", userID, "error", err)
			writeInternalError(w, "account deletion", err)
			return
		}
	}

	// Outstanding tokens must die with the account, and they must die BEFORE
	// it is deleted. The statements below only touch PostgreSQL; the gateway
	// enforces nothing but the Redis JTI blocklist and the per-user
	// revoked-before watermark (it never reads the sessions table), so a
	// deleted account's access token kept opening authenticated routes until
	// it expired: 15 minutes for the password and authorization-code grants,
	// an hour for the device grant (seen on the production deployment,
	// 2026-12-10: GET /api/v1/auth/me answered 200 after the deletion).
	// revokeTokensOnAccountDeletion writes both layers. It runs first and
	// fails closed: once the row is soft-deleted the password no longer
	// verifies, so a client asked to retry afterwards could only get 401.
	if err := h.revokeTokensOnAccountDeletion(r.Context(), userID, tenantIDStr); err != nil {
		slog.Error("Account deletion: token revocation failed - nothing deleted", "user_id", userID, "error", err)
		writeInternalError(w, "account deletion", err)
		return
	}

	// What the deletion will still have to do about the person's Sign in with
	// Apple authorization is read now: the statements below remove the
	// identity it asks about.
	var pending *socialGrantPending
	if userUUID, uerr := uuid.Parse(userID); uerr == nil {
		if tenantUUID, terr := uuid.Parse(tenantIDStr); terr == nil {
			pending = h.socialGrantPendingOf(r.Context(), userUUID, tenantUUID, grant)
		}
	}

	// Soft-delete user (tenant-scoped)
	if h.pool != nil {
		_, err := h.pool.Exec(r.Context(),
			accountDeletionSQL.softDeleteUser,
			userID, tenantIDStr)
		if err != nil {
			slog.Error("Account deletion: DB error", "user_id", userID, "error", err)
			writeInternalError(w, "account deletion", err)
			return
		}

		// Revoke all sessions (tenant-scoped)
		_, sErr := h.pool.Exec(r.Context(),
			accountDeletionSQL.revokeSessions,
			userID, tenantIDStr)
		if sErr != nil {
			slog.Error("Account deletion: session revoke failed", "user_id", userID, "error", sErr)
		}

		// Disable all credentials (tenant-scoped)
		_, cErr := h.pool.Exec(r.Context(),
			accountDeletionSQL.disableCredentials,
			userID, tenantIDStr)
		if cErr != nil {
			slog.Error("Account deletion: credential disable failed", "user_id", userID, "error", cErr)
		}

		// The credentials of the account give up its username (see
		// releaseCredentialIdentifiers); the account itself does so below, once
		// nothing reads the name any more.
		_, rcErr := h.pool.Exec(r.Context(),
			accountDeletionSQL.releaseCredentialIdentifiers,
			userID, tenantIDStr)
		if rcErr != nil {
			slog.Error("Account deletion: credential identifier release failed", "user_id", userID, "error", rcErr)
		}

		// SECURITY: Revoke all refresh tokens to prevent post-deletion token replay.
		_, rtErr := h.pool.Exec(r.Context(),
			accountDeletionSQL.revokeRefreshTokens,
			userID, tenantIDStr)
		if rtErr != nil {
			slog.Error("Account deletion: refresh token revoke failed", "user_id", userID, "error", rtErr)
		}
		_, ortErr := h.pool.Exec(r.Context(),
			accountDeletionSQL.revokeOIDCRefresh,
			userID, tenantIDStr)
		if ortErr != nil {
			slog.Error("Account deletion: OAuth refresh token revoke failed", "user_id", userID, "error", ortErr)
		}

		// GDPR Art. 17: Purge password history for deleted user. The table has
		// no tenant column, so the statement takes the user id alone.
		_, phErr := h.pool.Exec(r.Context(),
			accountDeletionSQL.purgePasswordHistory,
			userID)
		if phErr != nil {
			slog.Error("Account deletion: password history purge failed", "user_id", userID, "error", phErr)
		}

		// The account's social sign-in identities go with it: an identity that
		// still names a deleted account must not sign in again.
		_, eiErr := h.pool.Exec(r.Context(),
			accountDeletionSQL.purgeExternalIdentities,
			userID)
		if eiErr != nil {
			slog.Error("Account deletion: sign-in identity purge failed", "user_id", userID, "error", eiErr)
		}

		// GDPR Art. 17: Purge backup codes for deleted user.
		// (#215 R84) native UUID bindings - column-side ::text casts defeated
		// idx backup_codes/mfa_devices tenant+user indexes.
		if userUUID, perr := uuid.Parse(userID); perr == nil {
			if tenantUUID, terr := uuid.Parse(tenantIDStr); terr == nil {
				_, bcErr := h.pool.Exec(r.Context(),
					accountDeletionSQL.purgeBackupCodes,
					userUUID, tenantUUID)
				if bcErr != nil {
					slog.Error("Account deletion: backup codes purge failed", "user_id", userID, "error", bcErr)
				}

				// GDPR Art. 17: Purge MFA devices for deleted user.
				_, mfaErr := h.pool.Exec(r.Context(),
					accountDeletionSQL.purgeMFADevices,
					userUUID, tenantUUID)
				if mfaErr != nil {
					slog.Error("Account deletion: MFA devices purge failed", "user_id", userID, "error", mfaErr)
				}

				// The account's passkeys go with it: they live in their own table,
				// nothing else removes them for a self-deleted account, and one left
				// behind signed the deleted account in again.
				_, pkErr := h.pool.Exec(r.Context(),
					accountDeletionSQL.purgePasskeys,
					userUUID, tenantUUID)
				if pkErr != nil {
					// Not fatal for the deletion: the passkey login asks whether the
					// account may sign in, and this account is deleted.
					slog.Error("Account deletion: passkey purge failed - the account is deleted, so its passkeys still do not sign in", "user_id", userID, "error", pkErr)
				}
				// The account gives up its addresses and its name (see purgeEmails and
				// releaseUserHandles): the account is deleted and stays deleted, and a
				// person who deletes it can register again with the same address.
				_, emErr := h.pool.Exec(r.Context(),
					accountDeletionSQL.purgeEmails,
					userID)
				if emErr != nil {
					slog.Error("Account deletion: address purge failed", "user_id", userID, "error", emErr)
				}
				_, rhErr := h.pool.Exec(r.Context(),
					accountDeletionSQL.releaseUserHandles,
					userID, tenantIDStr)
				if rhErr != nil {
					slog.Error("Account deletion: handle release failed - the address and the name stay reserved", "user_id", userID, "error", rhErr)
				}
				// The anonymous device user gives up its device too (see
				// releaseAnonymousDevice), so the device can start over.
				if anonymous {
					if _, adErr := h.pool.Exec(r.Context(),
						accountDeletionSQL.releaseAnonymousDevice,
						userUUID, tenantUUID); adErr != nil {
						slog.Error("Account deletion: device release failed - the device cannot start another anonymous session", "user_id", userID, "error", adErr)
					}
				}
			} else {
				slog.Error("Account deletion: invalid tenant id, purge skipped", "error", terr)
			}
		} else {
			slog.Error("Account deletion: invalid user id, purge skipped", "error", perr)
		}
	}

	slog.Info("Account deleted (GDPR Art. 17)", "user_id", userID)

	// The person's Sign in with Apple authorization is taken back now that the
	// account is gone, on a clock of its own (revokeSocialGrantAfterDeletion):
	// the answer waits for Apple no longer than a moment, and whoever gives the
	// request up cannot cut the asking short.
	if pending != nil {
		h.revokeSocialGrantAfterDeletion(r.Context(), pending)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"message": "Account scheduled for deletion. All sessions revoked.",
	})
}

// revokeTokensOnAccountDeletion revokes every token of the user who is about
// to delete their account: the JTIs of their active sessions go to the Redis
// blocklist and a per-user revoked-before watermark makes the gateway reject
// every token issued up to now, including the ones no session links to (the
// authorization-code and device grants). A revocation that fails as a whole
// is returned: the caller must not report an account deleted while its
// tokens still open authenticated routes.
func (h *Handler) revokeTokensOnAccountDeletion(ctx context.Context, userID, tenantID string) error {
	if h.revocationMgr == nil {
		return nil
	}
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		return fmt.Errorf("parse user id: %w", err)
	}
	tenantUUID, err := uuid.Parse(tenantID)
	if err != nil {
		return fmt.Errorf("parse tenant id: %w", err)
	}
	if _, err := h.revocationMgr.RevokeUser(ctx, tenantUUID, userUUID, "account_deletion"); err != nil {
		return fmt.Errorf("revoke tokens: %w", err)
	}
	return nil
}

// --- Password Policy ---

// PasswordPolicyConfigRequest is the body for POST /api/v1/auth/password-policy.
type PasswordPolicyConfigRequest struct {
	MinLength      *int     `json:"min_length,omitempty"`
	RequireUpper   *bool    `json:"require_uppercase,omitempty"`
	RequireLower   *bool    `json:"require_lowercase,omitempty"`
	RequireDigit   *bool    `json:"require_digit,omitempty"`
	RequireSpecial *bool    `json:"require_special,omitempty"`
	Blacklist      []string `json:"blacklist,omitempty"`
}

func (h *Handler) passwordPolicy(w http.ResponseWriter, r *http.Request) {
	// (#719 R76 sa-49 follow-up) whole-handler platform:admin gate — the
	// bare /api/v1/auth/password-policy + /api/v1/auth/password/policy
	// routes bypassed the gate their /password-policy/config sibling has
	// (password_policy_config.go:23); PUT/POST here drive real
	// UpdatePasswordPolicy mutations.
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		policy := h.authSvc.PasswordPolicy()
		writeJSON(w, http.StatusOK, policy)
	case http.MethodPost, http.MethodPut:
		var req PasswordPolicyConfigRequest
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		// (R484 sa-57) the /config twin bounds blacklist ≤256 entries of
		// 1-128 chars (http.go config twin); this bare face passed the
		// slice through unvalidated - a 1MB body holds ~500k short entries
		// and ValidatePassword lowercases EVERY entry per password check,
		// turning the policy into a login-path CPU amplification switch.
		if len(req.Blacklist) > 256 {
			writeError(w, http.StatusBadRequest, "blacklist allows at most 256 entries")
			return
		}
		for _, b := range req.Blacklist {
			if len(b) == 0 || len(b) > 128 {
				writeError(w, http.StatusBadRequest, "blacklist entries must be 1-128 chars")
				return
			}
		}
		if err := h.authSvc.UpdatePasswordPolicy(req.MinLength, req.RequireUpper, req.RequireLower, req.RequireDigit, req.RequireSpecial, req.Blacklist); err != nil {
			writeError(w, http.StatusBadRequest, "invalid password policy configuration")
			return
		}
		policy := h.authSvc.PasswordPolicy()
		writeJSON(w, http.StatusOK, policy)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// passwordHistory handles GET /api/v1/auth/password-history.
// Returns a summary of the user's password history (count + last changed).
func (h *Handler) passwordHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	userIDStr := r.URL.Query().Get("user_id")
	if userIDStr == "" {
		userIDStr = r.Header.Get("X-User-ID")
	}
	// (R483 sa-53 F2) same-tenant BOLA: the query param used to override the
	// gateway-injected identity unchecked - any tenant user could enumerate
	// other users' password-rotation timeline (hash prefixes + timestamps).
	// Non-admin callers may only read their own history; admins keep the
	// cross-user view.
	if q := r.URL.Query().Get("user_id"); q != "" && q != r.Header.Get("X-User-ID") && !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "user_id query is restricted to platform admins")
		return
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid user_id is required")
		return
	}

	history, err := h.authSvc.GetPasswordHistory(r.Context(), userID)
	if err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":    userID.String(),
		"count":      len(history),
		"history":    history,
		"max_stored": h.authSvc.PasswordPolicy().HistoryCount,
	})
}

// lockoutPolicy handles GET/PUT /api/v1/auth/lockout-policy.
// Configures the account lockout threshold and duration.
// (#513 R298) login-velocity twin bounds (#168 R67) applied to the
// password-policy hot-update path: 0 < d <= 168h.
func validLockDuration(d time.Duration) bool {
	return d > 0 && d <= 168*time.Hour
}

func (h *Handler) lockoutPolicy(w http.ResponseWriter, r *http.Request) {
	// (R483 sa-53 F1) whole-handler platform:admin gate - the /config twin
	// was gated in #719 R76 but this bare face was missed by both rounds.
	// Runtime global lockout policy is attacker-relevant config: a plain
	// tenant user could set max_attempts=100 (bruteforce relaxation) or
	// max_attempts=1 + 167h lock (mass lockout DoS).
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		policy := h.authSvc.PasswordPolicy()
		writeJSON(w, http.StatusOK, map[string]any{
			"max_attempts":          policy.MaxAttempts,
			"lock_duration":         policy.LockDuration.String(),
			"require_captcha_after": policy.MaxAttempts - 1,
		})
	case http.MethodPut, http.MethodPost:
		var req struct {
			MaxAttempts  *int    `json:"max_attempts"`
			LockDuration *string `json:"lock_duration"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		policy := h.authSvc.PasswordPolicy()
		if req.MaxAttempts != nil {
			if *req.MaxAttempts < 1 || *req.MaxAttempts > 100 {
				writeError(w, http.StatusBadRequest, "max_attempts must be 1-100")
				return
			}
			policy.MaxAttempts = *req.MaxAttempts
		}
		if req.LockDuration != nil {
			d, err := time.ParseDuration(*req.LockDuration)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid lock_duration format (e.g. '15m', '1h')")
				return
			}
			// (#513 R298) mirror the login-velocity twin (#168 R67): a
			// negative duration flowed into locked_until = NOW() + negative
			// -> past timestamp -> lockout check never true (fail-open);
			// 100000h was a de-facto permanent lock.
			if !validLockDuration(d) {
				writeError(w, http.StatusBadRequest, "lock_duration out of range (must be > 0 and <= 168h)")
				return
			}
			policy.LockDuration = d
		}
		h.authSvc.SetPasswordPolicy(policy)
		writeJSON(w, http.StatusOK, map[string]any{
			"max_attempts":          policy.MaxAttempts,
			"lock_duration":         policy.LockDuration.String(),
			"require_captcha_after": policy.MaxAttempts - 1,
		})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// passkeyAutofill handles GET /api/v1/auth/webauthn/autofill.
// handleWebAuthnRegisterBeginAlias delegates to the full go-webauthn handler.
// Adapts SDK requests that send user_id in POST body to query param format.
func (h *Handler) handleWebAuthnRegisterBeginAlias(w http.ResponseWriter, r *http.Request) {
	// If user_id is in POST body but not query, move it to query for getTenantAndUser.
	if r.URL.Query().Get("user_id") == "" {
		if uid := r.Header.Get("X-User-ID"); uid != "" {
			q := r.URL.Query()
			q.Set("user_id", uid)
			r.URL.RawQuery = q.Encode()
		}
	}
	if h.waHandler != nil {
		h.waHandler.BeginRegistrationProxy(w, r)
		return
	}
	writeError(w, http.StatusServiceUnavailable, "WebAuthn handler not initialized")
}

func (h *Handler) handleWebAuthnRegisterFinishAlias(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("user_id") == "" {
		if uid := r.Header.Get("X-User-ID"); uid != "" {
			q := r.URL.Query()
			q.Set("user_id", uid)
			r.URL.RawQuery = q.Encode()
		}
	}
	if h.waHandler != nil {
		h.waHandler.FinishRegistrationProxy(w, r)
		return
	}
	writeError(w, http.StatusServiceUnavailable, "WebAuthn handler not initialized")
}

func (h *Handler) handleWebAuthnLoginBeginAlias(w http.ResponseWriter, r *http.Request) {
	if h.waHandler != nil {
		h.waHandler.BeginAuthenticationProxy(w, r)
		return
	}
	writeError(w, http.StatusServiceUnavailable, "WebAuthn handler not initialized")
}

func (h *Handler) handleWebAuthnLoginFinishAlias(w http.ResponseWriter, r *http.Request) {
	if h.waHandler != nil {
		h.waHandler.FinishAuthenticationProxy(w, r)
		return
	}
	writeError(w, http.StatusServiceUnavailable, "WebAuthn handler not initialized")
}

// handleWebAuthnListCredentials returns the user's registered WebAuthn credentials.
func (h *Handler) handleWebAuthnListCredentials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Get tenant from context, or fallback to X-Tenant-ID header
	tc, err := ggidtenant.FromContext(r.Context())
	// (#491 R280) tc.TenantID dereferenced BEFORE the err check: FromContext
	// returns (nil, err) when absent, so the documented X-Tenant-ID fallback
	// was dead code behind a nil-deref panic (recovered as a 500).
	var tenantID uuid.UUID
	if err != nil || tc == nil {
		tenantID = uuid.Nil
	} else {
		tenantID = tc.TenantID
	}
	if err != nil || tenantID == uuid.Nil {
		// Fallback to X-Tenant-ID header (set by gateway). (#925 R48)
		// Explicit 400 instead of silently degrading to uuid.Nil.
		var terr error
		tenantID, terr = uuid.Parse(r.Header.Get("X-Tenant-ID"))
		if terr != nil {
			writeError(w, http.StatusBadRequest, "invalid tenant id")
			return
		}
	}
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		// Try extracting from JWT in context
		if uid, ok := r.Context().Value(ctxUserIDKey{}).(uuid.UUID); ok {
			userIDStr = uid.String()
		}
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "user not identified")
		return
	}

	if h.waCredStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"credentials": []any{}})
		return
	}

	creds, err := h.waCredStore.GetCredentialsByUser(r.Context(), tenantID, userID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"credentials": []any{}})
		return
	}

	type credInfo struct {
		ID             string     `json:"id"`
		Name           string     `json:"name"`
		DeviceType     string     `json:"device_type"`
		Attachment     string     `json:"attachment,omitempty"`
		CreatedAt      time.Time  `json:"created_at"`
		LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
		Transports     []string   `json:"transports,omitempty"`
		BackupEligible bool       `json:"backup_eligible,omitempty"`
	}
	var list []credInfo = []credInfo{}
	for _, c := range creds {
		list = append(list, credInfo{
			ID:             c.ID.String(),
			Name:           c.Name,
			DeviceType:     c.Attachment,
			Attachment:     c.Attachment,
			CreatedAt:      c.CreatedAt,
			LastUsedAt:     c.LastUsedAt,
			Transports:     c.Transports,
			BackupEligible: c.BackupEligible,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"credentials": list})
}

// handleWebAuthnDeleteCredential removes a WebAuthn credential by ID.
func (h *Handler) handleWebAuthnDeleteCredential(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	credID := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/webauthn/credentials/")
	if credID == "" || credID == r.URL.Path {
		writeError(w, http.StatusBadRequest, "credential ID required")
		return
	}
	// Get tenant from context, or fallback to X-Tenant-ID header
	tc, err := ggidtenant.FromContext(r.Context())
	// (#491 R280) tc.TenantID dereferenced BEFORE the err check: FromContext
	// returns (nil, err) when absent, so the documented X-Tenant-ID fallback
	// was dead code behind a nil-deref panic (recovered as a 500).
	var tenantID uuid.UUID
	if err != nil || tc == nil {
		tenantID = uuid.Nil
	} else {
		tenantID = tc.TenantID
	}
	if err != nil || tenantID == uuid.Nil {
		tenantID, _ = uuid.Parse(r.Header.Get("X-Tenant-ID"))
	}
	if tenantID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}
	// SECURITY: extract userID from JWT context or X-User-ID header
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		if uid, ok := r.Context().Value(ctxUserIDKey{}).(uuid.UUID); ok {
			userIDStr = uid.String()
		}
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "user not identified")
		return
	}
	if h.waCredStore == nil {
		writeError(w, http.StatusServiceUnavailable, "WebAuthn credential store not initialized")
		return
	}
	// credID from URL path may be the UUID primary key or the raw credential_id.
	// Try parsing as UUID first (DB primary key), then fall back to raw bytes.
	if _, parseErr := uuid.Parse(credID); parseErr == nil {
		// It's a UUID — delete by primary key id column
		credUUID, _ := uuid.Parse(credID)
		if pool := h.getPool(); pool != nil {
			_, dErr := pool.Exec(r.Context(), `DELETE FROM webauthn_credentials WHERE id = $1 AND tenant_id = $2 AND user_id = $3`, credUUID, tenantID, userID)
			if dErr != nil {
				writeError(w, http.StatusInternalServerError, "failed to delete credential")
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if err := h.waCredStore.DeleteCredential(r.Context(), tenantID, []byte(credID), userID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete credential")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type ctxUserIDKey struct{}

// The browser will show available passkeys in the credential picker.
func (h *Handler) passkeyAutofill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Return a challenge + mediation=conditional for the browser to
	// prompt passkey autofill. The actual assertion is sent to
	// /api/v1/webauthn/auth/finish for verification.
	challenge, err := h.authSvc.GenerateWebAuthnChallenge(r.Context())
	if err != nil {
		// Fall back to a simple random challenge.
		challenge = uuid.New().String()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"mediation":        "conditional",
		"challenge":        challenge,
		"rpId":             "ggid.dev",
		"login_url":        "/api/v1/webauthn/auth/finish",
		"timeout":          60000,
		"userVerification": "preferred",
	})
}

// --- Magic Link (Passwordless Login) ---

func (h *Handler) magicLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Email string `json:"email"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Email == "" {
		writeError(w, http.StatusBadRequest, "email is required")
		return
	}

	// Look up user by email via identity client.
	tenantIDStr := r.Header.Get("X-Tenant-ID")
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing valid X-Tenant-ID header")
		return
	}

	ctx := ggidtenant.WithContext(r.Context(), &ggidtenant.Context{
		TenantID:       tenantID,
		IsolationLevel: ggidtenant.IsolationShared,
	})

	user, err := h.authSvc.LookupUser(ctx, tenantID, body.Email)
	if err != nil || user == nil {
		// (#355 R167) err was discarded entirely - an identity 5xx made
		// magic-link silently dead with zero logs. Response stays generic
		// (no existence leak); only the log gains the outage signal.
		if err != nil {
			slog.Error("magic-link lookup failed", "err", err, "email_hint_len", len(body.Email))
		}
		// Don't reveal whether email exists — return 200.
		writeJSON(w, http.StatusOK, map[string]string{
			"status":  "sent",
			"message": "If the email exists, a magic link has been sent.",
		})
		return
	}

	token, err := h.authSvc.IssueMagicLink(r.Context(), tenantID, user.ID, body.Email)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to issue magic link")
		return
	}

	// In production, send email. In dev mode (DEV_MODE=true), log the token.
	if devModeEnabled() {
		log.Printf("[DEV] magic link token for %s: %s", body.Email, token)
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "sent",
		"message": "If the email exists, a magic link has been sent.",
	})
}

// emailVerify handles POST /api/v1/auth/email/verify {"token": "..."}: the
// JSON form of opening the verification link.
func (h *Handler) emailVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Token string `json:"token"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		// Try query param fallback.
		body.Token = r.URL.Query().Get("token")
	}
	h.finishEmailVerification(w, r, body.Token)
}

func (h *Handler) emailResend(w http.ResponseWriter, r *http.Request) {
	h.sendVerification(w, r)
}

// sendVerification handles POST /api/v1/auth/send-verification and /api/v1/auth/email/resend.
//
// It mails a new verification link to an account named by its address, its
// username or its user id. The answer is the same whether or not the account
// exists and whether or not the mail went out: an unauthenticated caller must
// learn neither from the response. Both are in the log.
func (h *Handler) sendVerification(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Email    string `json:"email"`
		UserID   string `json:"user_id"`
		Username string `json:"username"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Email == "" && body.UserID == "" && body.Username == "" {
		writeError(w, http.StatusBadRequest, "email, username or user_id is required")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	sent := func() {
		writeJSON(w, http.StatusOK, map[string]string{
			"status":  "sent",
			"message": "If the email exists, a verification link has been sent.",
		})
	}

	// Checked before the lookup, so that the answer does not depend on it.
	if !h.authSvc.EmailDeliveryAvailable() {
		writeError(w, http.StatusServiceUnavailable, "email delivery is not configured")
		return
	}
	// The bound is per identifier: the address, the username the hosted
	// login page sends for what was typed into its username box, or the
	// account - whichever of them selects where the link goes. The request
	// is valid only with at least one of the three, so the key is never empty.
	identifier := body.UserID
	if identifier == "" {
		identifier = body.Email
	}
	if identifier == "" {
		identifier = body.Username
	}
	if err := h.authSvc.CheckEmailVerificationLimit(r.Context(), tc.TenantID, identifier, clientIP(r)); err != nil {
		writeError(w, http.StatusTooManyRequests, "too many verification requests")
		return
	}

	// The link goes to the account's own address. An address given by the
	// caller is honoured only when it is that address, so a link meant for
	// one person is never mailed to somebody else. A username names the
	// account and has no such reading: whatever address it belongs to is
	// where the link was going anyway.
	var user *service.UserInfo
	if body.UserID != "" {
		userID, perr := uuid.Parse(body.UserID)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
		user, err = h.authSvc.IdentityClient().GetUserByID(r.Context(), tc.TenantID, userID)
		if err != nil {
			slog.Error("send verification: user lookup failed", "err", err)
		}
	} else {
		identifier := body.Email
		if identifier == "" {
			identifier = body.Username
		}
		user, err = h.authSvc.LookupUser(r.Context(), tc.TenantID, identifier)
		if err != nil {
			slog.Error("send verification: lookup failed", "err", err, "identifier_len", len(identifier))
		}
	}
	if user == nil || user.ID == uuid.Nil || user.Email == "" ||
		(body.Email != "" && !strings.EqualFold(body.Email, user.Email)) {
		sent()
		return
	}

	if _, err := h.authSvc.SendVerificationEmail(r.Context(), tc.TenantID, user.ID, user.Email); err != nil {
		slog.Error("send verification: could not send", "tenant_id", tc.TenantID, "error", err)
	}
	sent()
}

// verifyEmail handles GET /api/v1/auth/verify-email?token=... - the link in
// the mail - and the same by POST with a JSON body for API clients.
func (h *Handler) verifyEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	token := r.URL.Query().Get("token")
	if token == "" && r.Method == http.MethodPost {
		var body struct {
			Token string `json:"token"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			token = body.Token
		}
	}
	h.finishEmailVerification(w, r, token)
}

// --- Helpers ---

// parseDeviceInfo extracts browser/os/device from User-Agent string.
func parseDeviceInfo(ua string) string {
	ua = strings.ToLower(ua)
	device := "Unknown"
	switch {
	case strings.Contains(ua, "iphone") || strings.Contains(ua, "android"):
		device = "Mobile"
	case strings.Contains(ua, "ipad"):
		device = "Tablet"
	case strings.Contains(ua, "mobile"):
		device = "Mobile"
	default:
		device = "Desktop"
	}

	browser := "Unknown"
	switch {
	case strings.Contains(ua, "edg/"):
		browser = "Edge"
	case strings.Contains(ua, "chrome/"):
		browser = "Chrome"
	case strings.Contains(ua, "firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "safari/"):
		browser = "Safari"
	case strings.Contains(ua, "curl/"):
		browser = "curl"
	}

	osName := "Unknown"
	switch {
	case strings.Contains(ua, "windows"):
		osName = "Windows"
	case strings.Contains(ua, "mac os") || strings.Contains(ua, "macos"):
		osName = "macOS"
	case strings.Contains(ua, "linux"):
		osName = "Linux"
	case strings.Contains(ua, "android"):
		osName = "Android"
	case strings.Contains(ua, "ios") || strings.Contains(ua, "iphone"):
		osName = "iOS"
	}

	return browser + "/" + osName + " (" + device + ")"
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	httputil.WriteJSON(w, status, data)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	ggiderrors.WriteSimpleAPIError(w, status, httpStatusToCode(status), msg)
}

// writeInternalError logs the actual error and returns a sanitized 500 response.
// Never expose internal error details to the HTTP client.
func writeInternalError(w http.ResponseWriter, op string, err error) {
	log.Printf("internal error in %s: %v", op, err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func writeAuthError(w http.ResponseWriter, err error) {
	writeAuthErrorWithTranslator(w, err, nil, nil)
}

// writeAuthErrorT is the i18n-aware version of writeAuthError.
// It translates error messages using the handler's translator when available,
// falling back to English defaults when translator is nil (backwards compatible).
//
//nolint:unused // kept for future i18n wiring
func (h *Handler) writeAuthErrorT(w http.ResponseWriter, r *http.Request, err error) {
	writeAuthErrorWithTranslator(w, err, h.translator, r)
}

// writeAuthErrorWithTranslator is the shared implementation that handles
// both i18n-translated and untranslated error responses.
func writeAuthErrorWithTranslator(w http.ResponseWriter, err error, tr *i18n.Translator, r *http.Request) {
	// resolveLocale returns "en" when translator or request is nil.
	getLocale := func() string {
		if tr == nil || r == nil {
			return "en"
		}
		return i18n.ResolveLocale(r.Header.Get("Accept-Language"), "en")
	}
	translate := func(key, fallback string) string {
		if tr == nil {
			return fallback
		}
		msg := tr.Translate(getLocale(), key)
		if msg == key {
			return fallback // key not found, use fallback
		}
		return msg
	}

	switch {
	case stderrors.Is(err, service.ErrInvalidCredentials):
		writeError(w, http.StatusUnauthorized, translate("error.invalid_credentials", "invalid credentials"))
	case stderrors.Is(err, service.ErrAccountLocked):
		writeError(w, http.StatusLocked, translate("error.account_locked", "account temporarily locked"))
	case stderrors.Is(err, service.ErrMFASetupRequired):
		writeError(w, http.StatusForbidden, "permission denied")
	case stderrors.Is(err, service.ErrRateLimited):
		writeError(w, http.StatusTooManyRequests, translate("error.rate_limit_exceeded", "rate limit exceeded"))
	case stderrors.Is(err, service.ErrSessionNotFound):
		writeError(w, http.StatusNotFound, translate("error.session_not_found", "session not found"))
	case stderrors.Is(err, service.ErrPasswordTooShort), stderrors.Is(err, service.ErrPasswordTooWeak):
		writeError(w, http.StatusBadRequest, "invalid request")
	case stderrors.Is(err, service.ErrPasswordReused):
		writeError(w, http.StatusConflict, "conflict")
	case stderrors.Is(err, service.ErrCredentialAlreadyExists):
		writeError(w, http.StatusConflict, translate("error.credential_already_exists", "username or email already registered"))
	case stderrors.Is(err, service.ErrInvalidResetToken):
		writeError(w, http.StatusBadRequest, translate("error.reset_token_invalid", "invalid or expired reset token"))
	default:
		var ge *ggiderrors.GGIDError
		if stderrors.As(err, &ge) {
			writeError(w, http.StatusInternalServerError, ge.Message)
			return
		}
		writeError(w, http.StatusInternalServerError, translate("error.internal_server_error", "internal server error"))
	}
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
	case http.StatusLocked:
		return "account_locked"
	default:
		if status >= 500 {
			return string(ggiderrors.ErrInternal)
		}
		return string(ggiderrors.ErrInternal)
	}
}

// (#498 R286) mirror of the gateway #123 R51 fix: proxy headers were read
// raw with X-Real-IP honored unconditionally and XFF taking the LEFTMOST
// (client-controlled) entry - rotating those headers minted a fresh
// password-reset cooldown key per request (rate-limit bypass family) and
// fed attacker-chosen IPs into login risk assessment. Headers are now
// honored only when the TCP peer is a trusted proxy, and XFF resolves to
// the RIGHTMOST entry (added by the last trusted proxy).
//
// (#394 R202 follow-up) the gateway's own value comes first. The gateway
// strips the client's copies of both headers and sets X-Real-IP to the
// address it vouched for (its rederiveClientIP). It deletes
// X-Forwarded-For, but Go's ReverseProxy adds that header again afterwards
// with the gateway's own TCP peer, the ingress pod. So of a request that
// came through the gateway the rightmost X-Forwarded-For entry was the
// ingress pod, never the client: every request was attributed to one
// cluster address, and the per-IP brute-force window held every client.
// Only an address is taken from the header: anything else would end up in
// a rate-limit key and in a record.
func clientIP(r *http.Request) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	if isTrustedProxyPeer(host) {
		if vouched := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(vouched) != nil {
			return vouched
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				ip := strings.TrimSpace(parts[i])
				if ip != "" {
					return ip
				}
			}
		}
	}
	return host
}

// isTrustedProxyPeer reports whether the TCP peer is a private-network
// address (our gateway/deployment overlays). Same prefix set as the
// gateway's isTrustedProxy.
func isTrustedProxyPeer(host string) bool {
	if strings.HasPrefix(host, "10.") || strings.HasPrefix(host, "192.168.") {
		return true
	}
	if strings.HasPrefix(host, "172.") {
		parts := strings.Split(host, ".")
		if len(parts) >= 2 {
			octet, _ := strconv.Atoi(parts[1])
			if octet >= 16 && octet <= 31 {
				return true
			}
		}
	}
	return false
}

// --- Social Login ---

// --- Phone OTP ---

func (h *Handler) phoneOTPSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Phone  string `json:"phone"`
		UserID string `json:"user_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Phone == "" {
		writeError(w, http.StatusBadRequest, "phone is required")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// (#310 R127 sa-230 D2 family) mirror the mfaSetup IDOR guard: the body
	// user_id must match the authenticated JWT subject (phone OTP send was
	// the same ungated sibling emailChange was).
	authHeader := r.Header.Get("Authorization")
	tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
	eclaims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(tokenStr, eclaims, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	}); err != nil {
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	if jwtSub, _ := eclaims["sub"].(string); jwtSub != userID.String() {
		slog.Error("phone OTP send IDOR attempt: body user_id does not match JWT subject",
			"body_user_id", body.UserID, "jwt_sub", jwtSub)
		writeError(w, http.StatusForbidden, "user_id does not match authenticated identity")
		return
	}
	if len(body.Phone) > 32 {
		writeError(w, http.StatusBadRequest, "invalid phone")
		return
	}

	otp, err := h.authSvc.SendPhoneOTP(r.Context(), tc.TenantID, userID, body.Phone)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	// Send OTP via configured SMS provider (twilio/sns/log).
	if h.smsSender != nil {
		if err := h.smsSender.SendSMS(body.Phone, "Your GGID verification code: "+otp); err != nil {
			log.Printf("SMS send failed for %s: %v", body.Phone, err)
		}
	} else {
		log.Printf("[DEV] phone OTP for %s: %s", body.Phone, otp)
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "sent",
		"message": "OTP sent to phone number",
	})
}

func (h *Handler) stepUpChallenge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		UserID string `json:"user_id"`
		Method string `json:"method"` // "password" or "mfa"
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// (#102 R44) SECURITY: challenges are single-use (GetDel) but InitStepUp
	// was callable unlimited times for ANY user - a single-guess oracle for
	// password/TOTP that bypasses login-path lockout. Bind the challenge to
	// the caller: only the authenticated user may step up themselves.
	caller := r.Header.Get("X-User-ID")
	if caller == "" || caller != userID.String() {
		writeError(w, http.StatusForbidden, "step-up challenges can only be initiated for the calling user")
		return
	}

	if body.Method == "" {
		body.Method = "password"
	}

	result, err := h.authSvc.InitStepUp(r.Context(), userID, body.Method)
	if err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) stepUpVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Challenge string `json:"challenge"`
		Code      string `json:"code"`     // for MFA method
		Password  string `json:"password"` // for password method
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Challenge == "" {
		writeError(w, http.StatusBadRequest, "challenge is required")
		return
	}

	result, err := h.authSvc.VerifyStepUp(r.Context(), body.Challenge, body.Code, body.Password)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// stepUpCheck checks if the current session requires step-up authentication
// for sensitive operations (e.g. password change within last 5 minutes).
func (h *Handler) stepUpCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid user identity")
		return
	}

	// Check if the user has a valid step-up token.
	token := r.Header.Get("X-Step-Up-Token")
	if token != "" {
		if err := h.authSvc.ValidateStepUpToken(r.Context(), token, userID); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"step_up_required": false,
				"message":          "step-up token valid",
			})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"step_up_required": true,
		"message":          "recent authentication required for this action",
		"trigger_url":      "/api/v1/auth/step-up",
	})
}

// stepUpTrigger handles step-up authentication.
// GET: checks if current session meets requested ACR level (via acr_values query param).
//
//	Returns 200 if sufficient, 403 + acr_values hint if step-up required.
//
// POST: initiates a step-up challenge (password or MFA).
func (h *Handler) stepUpTrigger(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.stepUpACRCheck(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		UserID string `json:"user_id"`
		Method string `json:"method"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		// If user_id not in body, try X-User-ID header.
		userIDStr := r.Header.Get("X-User-ID")
		body.UserID = userIDStr
	}
	if body.UserID == "" {
		body.UserID = r.Header.Get("X-User-ID")
	}

	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid or missing user_id")
		return
	}
	if body.Method == "" {
		body.Method = "mfa"
	}

	result, err := h.authSvc.InitStepUp(r.Context(), userID, body.Method)
	if err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// stepUpACRCheck handles GET /api/v1/auth/step-up?acr_values=...
// Checks if the current session's ACR level meets the requested level.
// Returns 200 if sufficient, 403 with acr_values hint if step-up is required.
func (h *Handler) stepUpACRCheck(w http.ResponseWriter, r *http.Request) {
	userIDStr := r.Header.Get("X-User-ID")
	if userIDStr == "" {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid user identity")
		return
	}

	acrValues := r.URL.Query().Get("acr_values")
	if acrValues == "" {
		acrValues = r.URL.Query().Get("acr")
	}
	if acrValues == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"step_up_required": false,
			"message":          "no acr_values requested",
		})
		return
	}

	// Current ACR from session context (default to 0 = no assurance).
	currentACR := r.Header.Get("X-ACR")
	if currentACR == "" {
		currentACR = "0"
	}

	satisfied, challenge, err := h.authSvc.ACRStepUpCheck(r.Context(), userID, currentACR, acrValues)
	if err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	if satisfied {
		writeJSON(w, http.StatusOK, map[string]any{
			"step_up_required": false,
			"acr":              currentACR,
		})
		return
	}

	// Step-up required — return 403 with hint.
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error":            "insufficient_authentication",
		"step_up_required": true,
		"acr_values":       acrValues,
		"max_age":          300,
		"challenge":        challenge,
	})
}

// changeEmail handles POST /api/v1/auth/change-email.
// Sends verification link to the new email address. Uses InitiateEmailChange service.
func (h *Handler) changeEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		UserID   string `json:"user_id"`
		OldEmail string `json:"old_email"`
		NewEmail string `json:"new_email"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.NewEmail == "" {
		writeError(w, http.StatusBadRequest, "new_email is required")
		return
	}
	if body.UserID == "" {
		body.UserID = r.Header.Get("X-User-ID")
	}

	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// (#310 R127 sa-230 D2) mirror the mfaSetup IDOR guard + register-path
	// email validation (the apply side is still a stub, but the entry point
	// must not be an IDOR the day it lands).
	authHeader := r.Header.Get("Authorization")
	tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
	eclaims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(tokenStr, eclaims, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	}); err != nil {
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	if jwtSub, _ := eclaims["sub"].(string); jwtSub != userID.String() {
		slog.Error("email change IDOR attempt: body user_id does not match JWT subject",
			"body_user_id", body.UserID, "jwt_sub", jwtSub)
		writeError(w, http.StatusForbidden, "user_id does not match authenticated identity")
		return
	}
	if _, err := mail.ParseAddress(body.NewEmail); err != nil || len(body.NewEmail) > 320 {
		writeError(w, http.StatusBadRequest, "invalid new_email")
		return
	}

	result, err := h.authSvc.InitiateEmailChange(r.Context(), userID, body.OldEmail, body.NewEmail)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}

	if devModeEnabled() {
		log.Printf("[DEV] email change tokens — old: %s, new: %s", result.OldEmailToken, result.NewEmailToken)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "sent",
		"message": "Verification links sent to both old and new email addresses.",
	})
}

// verifyEmailChange handles GET /api/v1/auth/verify-email-change?token=xxx&step=old|new.
func (h *Handler) verifyEmailChange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	token := r.URL.Query().Get("token")
	step := r.URL.Query().Get("step")
	if step == "" {
		step = "new"
	}
	if token == "" && r.Method == http.MethodPost {
		var body struct {
			Token string `json:"token"`
			Step  string `json:"step"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			token = body.Token
			if body.Step != "" {
				step = body.Step
			}
		}
	}
	if token == "" {
		writeError(w, http.StatusBadRequest, "token is required")
		return
	}

	applied, err := h.authSvc.ConfirmEmailChange(r.Context(), token, step)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}

	if applied {
		writeJSON(w, http.StatusOK, map[string]string{"status": "email_changed"})
	} else {
		writeJSON(w, http.StatusOK, map[string]string{
			"status":  "pending",
			"message": "One side confirmed. Waiting for the other email confirmation.",
		})
	}
}

// loginAttempts handles GET /api/v1/auth/login-attempts?username=xxx&limit=50
func (h *Handler) loginAttempts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY (#244 R97): login history (source IP + UA per attempt) is
	// reconnaissance material - admin scope required. No existing consumer
	// breaks (console has zero references; the SDK path-shaped call 405s
	// today).
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	username := r.URL.Query().Get("username")
	if username == "" {
		username = r.Header.Get("X-User-ID")
	}
	if username == "" {
		writeError(w, http.StatusBadRequest, "username query parameter is required")
		return
	}
	if len(username) > 64 || !validUsernameChars(username) {
		writeError(w, http.StatusBadRequest, "invalid username")
		return
	}

	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		var n int
		fmt.Sscanf(l, "%d", &n)
		if n > 0 {
			limit = n
		}
	}

	attempts, err := h.authSvc.GetLoginAttempts(r.Context(), username, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to query login attempts")
		return
	}
	// (#453 R240) tenant predicate: the store keys by username globally, so
	// the filter happens here - platform admins see everything (including
	// legacy "" entries), tenant admins only their own tenant's attempts.
	if !hasAuthScope(r.Header.Get("X-Scopes"), "platform:admin") {
		callerTenant := ""
		if tc, terr := ggidtenant.FromContext(r.Context()); terr == nil {
			callerTenant = tc.TenantID.String()
		}
		filtered := attempts[:0]
		for _, a := range attempts {
			if a.TenantID != "" && a.TenantID == callerTenant {
				filtered = append(filtered, a)
			}
		}
		attempts = filtered
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"username": username,
		"count":    len(attempts),
		"attempts": attempts,
	})
}

// rememberDevice handles POST /api/v1/auth/device.
// Records a trusted device fingerprint for the user.
// riskAssess handles POST /api/v1/auth/risk-assess.
// Evaluates login risk and returns whether step-up MFA is required.
// Body: {"user_id": "...", "ip": "...", "user_agent": "..."}
func (h *Handler) riskAssess(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		UserID    string `json:"user_id"`
		IP        string `json:"ip"`
		UserAgent string `json:"user_agent"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "valid user_id is required")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "tenant context required")
		return
	}

	ip := req.IP
	if ip == "" {
		ip = clientIP(r)
	}

	assessment := h.authSvc.AssessLoginRisk(r.Context(), tc.TenantID, userID, ip, req.UserAgent)

	writeJSON(w, http.StatusOK, map[string]any{
		"level":                string(assessment.Level),
		"score":                assessment.Score,
		"reasons":              assessment.Reasons,
		"requires_step_up":     assessment.RequiresStepUp,
		"requires_admin_alert": assessment.RequiresAdminAlert,
		"recommended_action": func() string {
			if assessment.RequiresStepUp {
				return "require_mfa"
			}
			if assessment.Score >= 70 {
				return "block"
			}
			return "allow"
		}(),
	})
}

func (h *Handler) rememberDevice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		UserID      string `json:"user_id"`
		Fingerprint string `json:"fingerprint"`
		DeviceName  string `json:"device_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validDeviceFingerprint(body.Fingerprint) {
		writeError(w, http.StatusBadRequest, "invalid fingerprint format")
		return
	}
	if len(body.DeviceName) > 128 {
		writeError(w, http.StatusBadRequest, "device_name too long")
		return
	}
	// (#455 R243) trust injection killed: user_id used to come from the
	// request body / X-User-ID header with no claims check, letting any
	// caller pre-mark MFA-bypass trust for an arbitrary victim. The user
	// segment of ggid:trusted_device:<tenant>:<user>:<fp> is now ALWAYS the
	// authenticated principal from the verified token.
	claims, err := h.parseTokenFromHeader(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}
	userUUID, err := userIDFromClaims(claims)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication failed")
		return
	}

	if err := h.authSvc.RememberTrustedDevice(r.Context(), userUUID, body.Fingerprint, body.DeviceName); err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "trusted",
		"message": "Device registered as trusted. MFA will be skipped for 30 days.",
	})
}

// --- Auth Hooks (Auth0 Actions equivalent) ---

func (h *Handler) manageHooks(w http.ResponseWriter, r *http.Request) {
	// (#424 R219) webhook registration/removal is admin semantics: the
	// route lives on the bare /api/v1/auth/* mux (not the gateway admin
	// prefix), so unauthenticated direct-to-auth callers (#410 shape)
	// could previously grow the hook store without bound and delete any
	// hook. ExecuteHooks has no live callers yet, but once wired,
	// pre-auth hooks gate the whole login flow - keep the store
	// admin-controlled now.
	if (r.Method == http.MethodPost || r.Method == http.MethodDelete) && !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var hook service.AuthHook
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&hook); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if len(hook.ID) > 128 {
			writeError(w, http.StatusBadRequest, "hook id too long")
			return
		}
		if hook.ID == "" {
			hook.ID = uuid.New().String()
		}
		if hook.Headers == nil {
			hook.Headers = make(map[string]string)
		}
		hook.Enabled = true
		h.hooks.RegisterHook(&hook)
		writeJSON(w, http.StatusCreated, map[string]string{"id": hook.ID, "status": "registered"})
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "id is required")
			return
		}
		h.hooks.RemoveHook(id)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// --- Passwordless (WebAuthn-only) ---

func (h *Handler) passwordlessRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// Passwordless registration = standard registration but no password required.
	// Instead, the user must complete WebAuthn registration.
	var body struct {
		UserID   string `json:"user_id"`
		Username string `json:"username"`
		Email    string `json:"email"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if body.Email == "" {
		writeError(w, http.StatusBadRequest, "email is required")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	userID, _ := uuid.Parse(body.UserID)
	if userID == uuid.Nil {
		userID = uuid.New()
	}

	// Create a random temporary password (user will never use it).
	tempPass, _ := crypto.GenerateRandomToken(32)
	username := body.Username
	if username == "" {
		username = body.Email
	}

	if err := h.authSvc.Register(r.Context(), tc.TenantID, userID, username, tempPass); err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]string{
		"user_id":  userID.String(),
		"message":  "Passwordless account created. Complete WebAuthn registration at /api/v1/webauthn/register/begin",
		"next_url": "/api/v1/webauthn/register/begin?user_id=" + userID.String(),
	})
}

// --- MFA WebAuthn (second factor) ---

func (h *Handler) mfaWebAuthnBegin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		UserID string `json:"user_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if body.UserID == "" {
		writeError(w, http.StatusBadRequest, "user_id is required")
		return
	}

	// Redirect to WebAuthn begin registration endpoint.
	writeJSON(w, http.StatusOK, map[string]string{
		"status":    "mfa_webauthn_challenge",
		"message":   "Complete WebAuthn registration as second factor",
		"begin_url": "/api/v1/webauthn/register/begin?user_id=" + body.UserID,
	})
}

func (h *Handler) mfaWebAuthnFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// (#53 R190, sa-139 falsification) this used to return 200
	// "mfa_webauthn_enrolled" WITHOUT reading the body or storing anything -
	// a placebo enrollment of a security control: the MFA begin twin points
	// at the REAL /webauthn/register/begin, but the finish faked success, so
	// a user following the advertised flow believed a second factor existed
	// that was never persisted. Proxy to the real registration finish (same
	// wiring as /auth/webauthn/register/finish: X-User-ID fallback + the
	// AAGUID-gated FinishRegistrationProxy); 503 if WebAuthn is down.
	h.handleWebAuthnRegisterFinishAlias(w, r)
}

// --- IdP Federation ---

func (h *Handler) idpConfig(w http.ResponseWriter, r *http.Request) {
	// (#947 R55) SECURITY: every method requires admin scope, mirroring
	// getSAMLConfig (#387 R193). The registry is platform-global (no tenant
	// filter) and each entry carries the federated IdP's SSO URL and trust
	// certificate; IdPConfig is the login-federation contract
	// (service/idp_federation.go), so AutoProvision entries mint accounts on
	// the day a login-flow consumer wires in. Also previously: bare map +
	// concurrent requests = runtime "concurrent map read and map write" fatal.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.idpMu.RLock()
		configs := make([]*service.IdPConfig, 0, len(h.idpConfigs))
		for _, c := range h.idpConfigs {
			configs = append(configs, c)
		}
		h.idpMu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{"configs": configs})

	case http.MethodPost:
		var cfg service.IdPConfig
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if cfg.ID == "" {
			cfg.ID = uuid.New().String()
		}
		cfg.Enabled = true
		h.idpMu.Lock()
		// (#947 R55) bound the registry: unbounded entries x 1MB bodies is a
		// memory-exhaustion vector on a platform-global namespace.
		if _, exists := h.idpConfigs[cfg.ID]; !exists && len(h.idpConfigs) >= maxIdPConfigs {
			h.idpMu.Unlock()
			writeError(w, http.StatusConflict, "idp config registry full")
			return
		}
		h.idpConfigs[cfg.ID] = &cfg
		h.idpMu.Unlock()
		writeJSON(w, http.StatusCreated, cfg)

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "id is required")
			return
		}
		h.idpMu.Lock()
		delete(h.idpConfigs, id)
		h.idpMu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// maxIdPConfigs caps the in-memory IdP federation registry (#947 R55).
const maxIdPConfigs = 100

// --- Logout All Devices ---

func (h *Handler) logoutAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	var body struct {
		UserID string `json:"user_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// (#952 R56) self-or-admin guard, mirroring session_invalidation_handler.go
	// (the sibling with the SAME revocation capability): logout-all used to
	// have zero gate - any tenant user could revoke every session and
	// refresh token of any tenant peer (incl. admins) by posting their
	// user_id, a repeatable targeted session-DoS primitive.
	callerUserID := r.Header.Get("X-User-ID")
	if callerUserID != body.UserID && !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "can only log out your own sessions (admin scope required for others)")
		return
	}

	if err := h.authSvc.LogoutAll(r.Context(), tc.TenantID, userID, uuid.Nil); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to logout all devices")
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"logged_out_all": true})
}

// --- Email Change (Dual Confirmation) ---

func (h *Handler) emailChange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		UserID   string `json:"user_id"`
		OldEmail string `json:"old_email"`
		NewEmail string `json:"new_email"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	// (#310 R127 sa-231) the guard landed on the changeEmail twin in the
	// main commit but THIS handler (/email/change) is the live IDOR: the
	// confirm chain is fully implemented (token via GetDel + apply), so an
	// unguarded initiate = full email-hijack entry. Same guard as mfaSetup.
	jwtauthHeader := r.Header.Get("Authorization")
	jwtTokenStr := strings.TrimPrefix(jwtauthHeader, "Bearer ")
	jwtc := jwt.MapClaims{}
	if _, jerr := jwt.ParseWithClaims(jwtTokenStr, jwtc, func(tok *jwt.Token) (any, error) {
		if _, ok := tok.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %s", tok.Header["alg"])
		}
		return h.authSvc.PublicKey(), nil
	}); jerr != nil {
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	if jwtSub, _ := jwtc["sub"].(string); jwtSub != userID.String() {
		slog.Error("email change IDOR attempt: body user_id does not match JWT subject",
			"body_user_id", body.UserID, "jwt_sub", jwtSub)
		writeError(w, http.StatusForbidden, "user_id does not match authenticated identity")
		return
	}
	if _, merr := mail.ParseAddress(body.NewEmail); merr != nil || len(body.NewEmail) > 320 {
		writeError(w, http.StatusBadRequest, "invalid new_email")
		return
	}

	result, err := h.authSvc.InitiateEmailChange(r.Context(), userID, body.OldEmail, body.NewEmail)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}

	if devModeEnabled() {
		log.Printf("[DEV] email change tokens — old: %s, new: %s", result.OldEmailToken, result.NewEmailToken)
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "sent",
		"message": "Verification links sent to both old and new email addresses.",
	})
}

func (h *Handler) emailChangeConfirm(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Token string `json:"token"`
		Step  string `json:"step"` // "old" or "new"
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	applied, err := h.authSvc.ConfirmEmailChange(r.Context(), body.Token, body.Step)
	if err != nil {
		writeError(w, http.StatusBadRequest, "email change confirmation failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"confirmed": true,
		"applied":   applied,
	})
}

// --- Auth0 Lock Compatible Endpoints ---

// authorize handles the Auth0-compatible /authorize endpoint.
// Supports client_id + connection parameters like Auth0 Lock.
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client_id")
	connection := r.URL.Query().Get("connection")
	responseType := r.URL.Query().Get("response_type")
	redirectURI := r.URL.Query().Get("redirect_uri")

	if clientID == "" {
		writeError(w, http.StatusBadRequest, "client_id is required")
		return
	}

	// If connection is specified, redirect to that social provider.
	if connection != "" && connection != "Username-Password-Authentication" {
		// Social connection - hand back the URL that starts the social flow.
		// It carries the same rules as a direct link to the start endpoint: a
		// client_id with an S256 code_challenge makes it an authorization-code
		// + PKCE sign-in, so the Lock client gets a code at its redirect_uri
		// instead of a token in the fragment.
		scheme := "https"
		if r.TLS == nil {
			scheme = "http"
		}
		host := r.Host
		if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
			host = fh
		}
		socialQ := url.Values{}
		for _, key := range []string{"redirect_uri", "client_id", "code_challenge", "code_challenge_method", "state", "nonce", "scope"} {
			if v := r.URL.Query().Get(key); v != "" {
				socialQ.Set(key, v)
			}
		}
		authURL := fmt.Sprintf("%s://%s/api/v1/auth/social/%s?%s",
			scheme, host, url.PathEscape(connection), socialQ.Encode())
		writeJSON(w, http.StatusOK, map[string]string{
			"redirect_to": authURL,
			"connection":  connection,
			"client_id":   clientID,
		})
		return
	}

	// Database connection — return login page parameters for Lock.
	writeJSON(w, http.StatusOK, map[string]any{
		"client_id":     clientID,
		"response_type": responseType,
		"redirect_uri":  redirectURI,
		"connection":    connection,
		"domain":        r.Host,
		"state":         r.URL.Query().Get("state"),
	})
}

// dbConnectionsSignup handles Auth0 Lock's /dbconnections/signup endpoint.
func (h *Handler) dbConnectionsSignup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var body struct {
		Email      string `json:"email"`
		Password   string `json:"password"`
		Connection string `json:"connection"`
		ClientID   string `json:"client_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tc, err := ggidtenant.FromContext(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing tenant context")
		return
	}

	userID := uuid.New()
	username := body.Email
	if username == "" {
		writeError(w, http.StatusBadRequest, "email is required")
		return
	}

	if err := h.authSvc.Register(r.Context(), tc.TenantID, userID, username, body.Password); err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"_id":   userID.String(),
		"email": body.Email,
	})
}

// handleSocial routes social login requests: /api/v1/auth/social/{provider} and /api/v1/auth/social/{provider}/callback
// listSocialConnectors returns the social sign-in buttons the login page
// should render: the static registry (env-registered connectors) PLUS the
// providers configured per tenant through the console "Quick setup"
// (tenant_idp_configs rows of idp_type 'oidc' whose name is a supported
// provider slug). The tenant is taken from X-Tenant-ID / ?tenant_id= - the
// same pre-auth resolution the social login flow itself uses - so the list
// never leaks another tenant's providers. Static connectors win on conflict.
func (h *Handler) listSocialConnectors(w http.ResponseWriter, r *http.Request) {
	type connectorInfo struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Provider string `json:"provider"`
		Icon     string `json:"icon,omitempty"`
		// Native is present only for a request that names its own OAuth
		// client (client_id): whether that client may sign in with this
		// provider from a native app. Native sign-in is registered per
		// client, so the answer belongs to the client asking and says
		// nothing about any other. Without the parameter the field is
		// absent and the listing is what it has always been.
		Native *bool `json:"native,omitempty"`
		// Scope says where the connector comes from for the client named:
		// "client" for one the app owns, "tenant" for the tenant's, "static"
		// for one registered in the environment.
		Scope string `json:"scope"`
	}
	// The OAuth client the request names for itself, if any (see Native).
	clientID := nativeListingClient(r)
	connectors := make([]connectorInfo, 0, 8)
	bySlug := make(map[string]int, 8)
	for _, id := range h.socialReg.List() {
		conn, err := h.socialReg.Get(id)
		if err != nil {
			continue
		}
		bySlug[conn.ID()] = len(connectors)
		item := connectorInfo{
			ID: conn.ID(), Name: conn.DisplayName(), Provider: conn.ID(), Icon: conn.ID(),
			Scope: "static",
		}
		if clientID != "" {
			no := false
			item.Native = &no
		}
		connectors = append(connectors, item)
	}

	// Tenant-configured providers (console Quick setup). A missing tenant,
	// a database-less dev instance or a bad tenant id is not an error: the
	// static list alone is returned.
	lister := h.socialConnectorLister
	if lister == nil && h.pool != nil {
		lister = h.listSocialConnectorRows
	}
	if lister != nil {
		if tenantID, err := resolveSocialTenant(r); err == nil {
			tenantRows, err := lister(r.Context(), tenantID, clientID)
			if err == nil {
				for _, row := range tenantRows {
					if i, ok := bySlug[row.Slug]; ok {
						// A static connector wins on conflict, as before. The
						// tenant row alone knows about native sign-in.
						if clientID != "" {
							yes := row.Native
							connectors[i].Native = &yes
						}
						continue
					}
					bySlug[row.Slug] = len(connectors)
					item := connectorInfo{
						ID: row.ID, Name: socialProviderDisplayName(row.Slug), Provider: row.Slug, Icon: row.Slug,
						Scope: row.Scope.String(),
					}
					if clientID != "" {
						yes := row.Native
						item.Native = &yes
					}
					connectors = append(connectors, item)
				}
			} else {
				slog.Warn("social connectors: tenant provider query failed", "err", err)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"connectors": connectors,
	})
}

// nativeListingClient is the OAuth client a listing request names for itself
// (client_id, under the same bound the native endpoint puts on it), or empty.
// Anything else counts as absent: the caller then gets the plain listing and
// reads a missing field as "not registered".
func nativeListingClient(r *http.Request) string {
	v := strings.TrimSpace(r.URL.Query().Get("client_id"))
	if v == "" || len(v) > 128 || strings.ContainsAny(v, " \t\r\n+") {
		return ""
	}
	return v
}

func (h *Handler) forceLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: admin scope required for force logout.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}

	headerTenant := r.Header.Get("X-Tenant-ID")
	if headerTenant == "" {
		writeError(w, http.StatusForbidden, "X-Tenant-ID header required")
		return
	}

	var body struct {
		TenantID        string `json:"tenant_id"`
		UserID          string `json:"user_id"`
		ExceptSessionID string `json:"except_session_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// SECURITY: body tenant_id must match caller's tenant.
	// Only platform:admin can operate cross-tenant.
	tenantIDStr := headerTenant
	if body.TenantID != "" && body.TenantID != headerTenant {
		if !hasPlatformAdminScope(r) {
			writeError(w, http.StatusForbidden, "cross-tenant force logout requires platform:admin scope")
			return
		}
		tenantIDStr = body.TenantID
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid X-Tenant-ID header")
		return
	}
	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	exceptSessionID := uuid.Nil
	if body.ExceptSessionID != "" {
		// (#981 R66) the field is optional, but a value that IS provided must
		// parse — the old `_` swallowed garbage into uuid.Nil, silently
		// flipping "keep this one session" into "revoke everything".
		var perr error
		exceptSessionID, perr = uuid.Parse(body.ExceptSessionID)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "invalid except_session_id")
			return
		}
	}

	count, err := h.authSvc.ForceLogout(r.Context(), tenantID, userID, exceptSessionID)
	if err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	// Audit: force logout (admin action)
	h.publishAuditEvent("user.force_logout", "success", tenantID, userID)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"revoked_count": count,
		"message":       fmt.Sprintf("revoked %d sessions", count),
	})
}

// sessionLimit handles POST /api/v1/auth/sessions/limit.
// Enforces the concurrent session limit for a user.
func (h *Handler) sessionLimit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// SECURITY: admin scope required for session limit enforcement.
	if !hasAdminScope(r) {
		writeError(w, http.StatusForbidden, "admin scope required")
		return
	}

	headerTenant := r.Header.Get("X-Tenant-ID")
	if headerTenant == "" {
		writeError(w, http.StatusForbidden, "X-Tenant-ID header required")
		return
	}

	var body struct {
		TenantID string `json:"tenant_id"`
		UserID   string `json:"user_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// SECURITY: body tenant_id must match caller's tenant.
	// Only platform:admin can operate cross-tenant.
	tenantIDStr := headerTenant
	if body.TenantID != "" && body.TenantID != headerTenant {
		if !hasPlatformAdminScope(r) {
			writeError(w, http.StatusForbidden, "cross-tenant session limit requires platform:admin scope")
			return
		}
		tenantIDStr = body.TenantID
	}
	tenantID, err := uuid.Parse(tenantIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid X-Tenant-ID header")
		return
	}
	userID, err := uuid.Parse(body.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid user_id")
		return
	}

	if err := h.authSvc.EnforceSessionLimit(r.Context(), tenantID, userID); err != nil {
		writeInternalError(w, "auth handler", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"message": "session limit enforced",
	})
}

// securityPasswordPolicy handles GET/PUT /api/v1/security/password-policy.
// GET returns the current policy; PUT updates it at runtime.
func (h *Handler) securityPasswordPolicy(w http.ResponseWriter, r *http.Request) {
	// (#719 R76 sa-49 follow-up) whole-handler platform:admin gate — bare
	// twin of the auth password-policy face; runtime policy mutation.
	if !hasPlatformAdminScope(r) {
		writeError(w, http.StatusForbidden, "platform:admin scope required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"policy": h.authSvc.GetPasswordPolicy(),
		})

	case http.MethodPut:
		var policy struct {
			MinLength      int      `json:"min_length"`
			RequireUpper   bool     `json:"require_upper"`
			RequireLower   bool     `json:"require_lower"`
			RequireDigit   bool     `json:"require_digit"`
			RequireSpecial bool     `json:"require_special"`
			Blacklist      []string `json:"blacklist"`
			HistoryCount   int      `json:"history_count"`
			MaxAttempts    int      `json:"max_attempts"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
		if err := json.NewDecoder(r.Body).Decode(&policy); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		// (#719 R482 sa-50 F1) dfcc31395 added the gate but no bounds -
		// this twin bypassed the UpdatePasswordPolicy clamp its sibling has
		// (auth_service.go:706 hard-clamps MinLength 1..128). min_length=0
		// disabled the complexity floor outright (password_service.go:51);
		// huge values bricked password changes; blacklist was unbounded.
		if policy.MinLength < 1 || policy.MinLength > 128 {
			writeError(w, http.StatusBadRequest, "min_length must be 1-128")
			return
		}
		if policy.MaxAttempts < 1 || policy.MaxAttempts > 1000 {
			writeError(w, http.StatusBadRequest, "max_attempts must be 1-1000")
			return
		}
		if policy.HistoryCount < 0 || policy.HistoryCount > 50 {
			writeError(w, http.StatusBadRequest, "history_count must be 0-50")
			return
		}
		if len(policy.Blacklist) > 256 {
			writeError(w, http.StatusBadRequest, "blacklist allows at most 256 entries")
			return
		}
		for _, b := range policy.Blacklist {
			if len(b) == 0 || len(b) > 128 {
				writeError(w, http.StatusBadRequest, "blacklist entries must be 1-128 chars")
				return
			}
		}
		// (R485 sa-59 F1) merge, not replace: this face used to construct a
		// whole new conf.PasswordPolicy, silently zeroing MaxLength (the
		// long-password DoS bound), LockDuration (bruteforce lockout
		// window) and MaxAgeDays (password aging) on every save. Mirror
		// the bare lockout face's read-modify-write semantics.
		cur := h.authSvc.PasswordPolicy()
		cur.MinLength = policy.MinLength
		cur.RequireUpper = policy.RequireUpper
		cur.RequireLower = policy.RequireLower
		cur.RequireDigit = policy.RequireDigit
		cur.RequireSpecial = policy.RequireSpecial
		cur.Blacklist = policy.Blacklist
		cur.HistoryCount = policy.HistoryCount
		cur.MaxAttempts = policy.MaxAttempts
		h.authSvc.SetPasswordPolicy(cur)
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "updated",
			"policy": h.authSvc.GetPasswordPolicy(),
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// issueAuthTicket creates a short-lived ticket in Redis after passwordless verification.
// The ticket can be exchanged at the OAuth /authorize endpoint for an authorization code,
// which is then exchanged for JWT via standard grant_type=authorization_code.
// This is the standard bridge for all passwordless auth (passkey, SMS OTP, email OTP).
func (h *Handler) issueAuthTicket(ctx context.Context, tenantID, userID uuid.UUID, scopes []string) (string, error) {
	if h.rdb == nil {
		return "", fmt.Errorf("redis not configured for auth tickets")
	}

	ticket, err := crypto.GenerateRandomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate ticket: %w", err)
	}

	ticketData, _ := json.Marshal(map[string]any{
		"tenant_id": tenantID.String(),
		"user_id":   userID.String(),
		"scopes":    scopes,
		"issued_at": time.Now().Unix(),
	})

	key := "auth_ticket:" + ticket
	if err := h.rdb.Set(ctx, key, ticketData, service.AuthTicketTTL).Err(); err != nil {
		return "", fmt.Errorf("store ticket: %w", err)
	}

	return ticket, nil
}
