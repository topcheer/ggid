package server

import (
	"encoding/json"
	stderrors "errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/pkg/tenant"
)

// Sign in with Apple from the platform's own sign-in sheet.
//
// The browser flow sends the person to Apple's page and has the result
// posted back to this service. An app on iOS or macOS can instead ask
// ASAuthorizationController: the sheet returns an authorization code to the
// app, the app hands it here, and from the exchange on everything is the
// browser flow's - the same account choice (/api/v1/auth/social/provision)
// and the same single-use ticket for /oauth/authorize. The session the app
// ends with carries a refresh token, as any authorization-code sign-in does.
//
//	POST /api/v1/auth/social/apple/native
//	{
//	  "code": "<authorizationCode of ASAuthorizationAppleIDCredential>",
//	  "user": {"first_name": "Ada", "last_name": "Lovelace"}, // first authorization only
//	  "client_id": "...", "redirect_uri": "...",
//	  "code_challenge": "...", "code_challenge_method": "S256",
//	  "scope": "...", "state": "...", "nonce": "..."
//	}
//
// A known account is answered {"redirect": <url>}: the app calls that URL
// without following the redirect and takes the code from its Location, as it
// does for a consent URL. When the person has to choose between a new
// account and an existing one, the answer is {"account_choice": {...}} and
// the app posts the choice to the provision endpoint. Every other answer is
// {"error": ..., "error_code": ...}.
//
// Which Apple client the code was issued for is not the request's to say.
// The connector's native_apps map gives it by the OAuth client: the App ID
// (Bundle ID) of the app registered for that client. An app cannot have
// this service exchange a code for some other app's client.
//
// The app's `user` object is the app's own statement. Its name is a display
// value and is taken; its email is dropped by the connector. An address is
// whatever Apple puts in the ID token, because that is the only one Apple
// stands behind - and an address is what accounts are matched by.
func (h *Handler) handleSocialNative(w http.ResponseWriter, r *http.Request) {
	provider, _, err := parseSocialPath(r.URL.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	req, oauthParams, ok := readSocialNativeRequest(w, r)
	if !ok {
		return
	}

	tenantID, err := resolveSocialTenant(r)
	if err != nil {
		writeProvisionError(w, http.StatusBadRequest, "invalid_request",
			"tenant context required: set X-Tenant-ID header or ?tenant_id= param")
		return
	}
	// The app's own connector for the provider when it has one, else the
	// tenant's (social_client_config.go).
	cfg, scope, err := h.resolveSocialConfig(r.Context(), tenantID, oauthParams.ClientID, provider)
	if err != nil {
		writeSocialConfigErrorAt(w, provider, err, scope)
		return
	}
	connector, err := h.newSocialConnector(provider, cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, "request failed")
		return
	}
	native, ok := connector.(social.NativeCodeConnector)
	if !ok {
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", "this provider has no native sign-in")
		return
	}

	// Never from the request: the app's own client decides which Apple
	// client its code is exchanged for.
	appID := strings.TrimSpace(cfg.NativeApps[oauthParams.ClientID])
	if appID == "" {
		slog.Warn("social native: client is not registered for native sign-in",
			"provider", provider, "tenant", tenantID, "client_id", oauthParams.ClientID)
		writeProvisionError(w, http.StatusForbidden, "native_not_enabled",
			"native sign-in is not enabled for this client")
		return
	}

	slog.Info("social native: exchanging", "provider", provider, "tenant", tenantID)
	info, err := native.HandleNativeCode(r.Context(), req.Code, appID, string(req.User))
	if err != nil {
		if stderrors.Is(err, social.ErrCodeRejected) {
			// Expired, used already, or issued for another app: the sheet
			// has to be shown again. Nothing is wrong at this end.
			slog.Info("social native: code rejected", "provider", provider, "tenant", tenantID)
			writeProvisionError(w, http.StatusBadRequest, "invalid_code",
				"the authorization code was rejected")
			return
		}
		slog.Error("social native: exchange", "provider", provider, "err", err)
		writeProvisionError(w, http.StatusBadGateway, "upstream_error",
			"failed to exchange authorization code")
		return
	}

	r = r.WithContext(tenant.WithContext(r.Context(), &tenant.Context{
		TenantID:       tenantID,
		IsolationLevel: tenant.IsolationShared,
	}))
	st := &socialState{
		TenantID:    tenantID,
		Provider:    provider,
		RedirectURI: oauthParams.RedirectURI,
		OAuth:       oauthParams,
		CreatedAt:   time.Now(),
	}
	userID, choose, err := h.settleSocialUser(r.Context(), st, info, cfg.AccountLinkingPrompt)
	switch {
	case err != nil:
		slog.Error("social native: provision", "provider", provider, "err", err)
		writeProvisionError(w, http.StatusInternalServerError, "server_error", "failed to provision user")
		return
	case choose:
		h.answerAccountChoice(w, st, info)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	h.finishSocialProvision(w, r, st, userID)
}

// socialNativeBodyLimit caps the body of a native sign-in: a code, a name
// and the authorize parameters fit in a fraction of it.
const socialNativeBodyLimit = 16 << 10

// socialNativeRequest is the JSON body of a native sign-in.
type socialNativeRequest struct {
	Code                string          `json:"code"`
	User                json.RawMessage `json:"user"`
	ClientID            string          `json:"client_id"`
	RedirectURI         string          `json:"redirect_uri"`
	CodeChallenge       string          `json:"code_challenge"`
	CodeChallengeMethod string          `json:"code_challenge_method"`
	Scope               string          `json:"scope"`
	State               string          `json:"state"`
	Nonce               string          `json:"nonce"`
}

// readSocialNativeRequest decodes the body and validates the authorize
// parameters. There is no browser to continue to, so a native sign-in is
// always the authorization-code flow, and they are checked exactly as at
// the start endpoint; /oauth/authorize then checks redirect_uri against the
// client's registration before any code is issued. The error response is
// written here; ok is false when it was.
func readSocialNativeRequest(w http.ResponseWriter, r *http.Request) (*socialNativeRequest, *socialOAuthParams, bool) {
	var req socialNativeRequest
	r.Body = http.MaxBytesReader(w, r.Body, socialNativeBodyLimit)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return nil, nil, false
	}
	q := url.Values{
		"client_id":             {req.ClientID},
		"code_challenge":        {req.CodeChallenge},
		"code_challenge_method": {req.CodeChallengeMethod},
		"state":                 {req.State},
		"nonce":                 {req.Nonce},
		"scope":                 {req.Scope},
	}
	oauthParams, err := parseSocialOAuthParams(q)
	switch {
	case err != nil:
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return nil, nil, false
	case oauthParams == nil:
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", "client_id is required for native sign-in")
		return nil, nil, false
	case strings.TrimSpace(req.Code) == "":
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", "code is required")
		return nil, nil, false
	}
	if err := validateSocialOAuthRedirectURI(req.RedirectURI); err != nil {
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return nil, nil, false
	}
	oauthParams.RedirectURI = req.RedirectURI
	return &req, oauthParams, true
}

// answerAccountChoice is renderAccountLinkingPage for an app: the identity
// is parked the same way, and the answer is the state the app posts to the
// provision endpoint with the person's choice, instead of a page.
func (h *Handler) answerAccountChoice(w http.ResponseWriter, st *socialState, info *social.UserInfo) {
	slog.Info("social native: account choice required", "provider", st.Provider, "tenant", st.TenantID)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"account_choice": socialAccountChoice{
			State:     parkPendingIdentity(st, info),
			Provider:  st.Provider,
			Email:     info.Email,
			Name:      info.Name,
			ExpiresIn: int(socialLinkStateTTL.Seconds()),
		},
	})
}

// socialAccountChoice is what an app is answered when the person has to
// choose between a new account and an existing one.
type socialAccountChoice struct {
	// State is posted to /api/v1/auth/social/provision with the choice.
	State string `json:"state"`
	// Provider is the connector the identity was verified with.
	Provider string `json:"provider"`
	// Email is the address the provider asserted, when it asserted one.
	Email string `json:"email,omitempty"`
	// Name is the display name of the first authorization, when there is one.
	Name string `json:"name,omitempty"`
	// ExpiresIn is how long the choice may take, in seconds.
	ExpiresIn int `json:"expires_in"`
}
