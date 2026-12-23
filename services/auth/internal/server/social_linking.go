package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ggid/ggid/pkg/social"
	"github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/auth/internal/service"
)

// Account linking for a first social sign-in.
//
// A tenant turns it on with "account_linking_prompt": true in the provider's
// config. From then on a provider identity that belongs to no user is not
// turned into a new account silently. The person lands on a page with two
// choices: create a new account, or prove control of an existing one
// (username and password, plus the authenticator code when the account has
// MFA) and bind the identity to it.
//
// The verified identity waits in a server-side state entry meanwhile. Nothing
// is written to the database before the choice, so closing the tab leaves no
// half-made account behind, and the password check is the ordinary login
// handler run against the same request, so brute-force protection, account
// lockout and the login audit trail apply unchanged.

const (
	// socialProvisionPath is where the account-linking page posts the choice.
	// It sits under the /api/v1/auth/social/ prefix the gateway publishes and
	// is registered as an exact route, which wins over the provider prefix.
	socialProvisionPath = "/api/v1/auth/social/provision"

	// socialLinkStateTTL is how long a verified identity waits for the
	// account choice.
	socialLinkStateTTL = 10 * time.Minute
)

// The identity service accepts a username of 3-64 characters that contains
// none of '@', whitespace or control characters and does not start with '+'.
// It refuses an address as a username on purpose: a username that reads like
// somebody's address made lookups by identifier ambiguous (#255 R103).
const (
	socialUsernameMinLen = 3
	socialUsernameMaxLen = 64
)

// socialUsername is the name of an account created for a provider identity:
// the local part of its address where there is a usable one, and the provider
// with the identity's own id otherwise. tag, when not empty, is appended to
// keep the name apart from an account that already holds it.
func socialUsername(info *social.UserInfo, tag string) string {
	name := sanitizeUsername(localPart(info.Email))
	if len(name) < socialUsernameMinLen {
		name = sanitizeUsername(info.Provider + "_" + info.ExternalID)
	}
	if tag != "" {
		name = sanitizeUsername(name + "-" + tag)
	}
	return name
}

// socialUsernameTag names a provider identity in six characters, the same ones
// every time: the first bytes of the hash of the provider and of its id.
func socialUsernameTag(info *social.UserInfo) string {
	sum := sha256.Sum256([]byte(info.Provider + "\x00" + info.ExternalID))
	return hex.EncodeToString(sum[:])[:6]
}

// localPart is what stands before the '@' of an address, and nothing when the
// string is not an address.
func localPart(address string) string {
	local, _, found := strings.Cut(address, "@")
	if !found {
		return ""
	}
	return local
}

// sanitizeUsername keeps the characters a username is made of, writes one '-'
// for a run of any other, and cuts the result to the accepted length.
func sanitizeUsername(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
			dash = false
		default:
			if !dash {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	name := strings.Trim(b.String(), "._-")
	if len(name) > socialUsernameMaxLen {
		name = strings.Trim(name[:socialUsernameMaxLen], "._-")
	}
	return name
}

// createSocialUser provisions a new user for a provider identity (JIT
// provisioning), under a name the identity service accepts.
func (h *Handler) createSocialUser(ctx context.Context, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, error) {
	if h.socialUserCreator != nil {
		return h.socialUserCreator(ctx, tenantID, info)
	}
	displayName := info.Name
	if displayName == "" {
		displayName = info.Email
	}

	client := h.authSvc.IdentityClient()
	username := socialUsername(info, "")
	user, err := client.CreateUserFromSocial(ctx, tenantID, username, info.Email, displayName,
		info.Provider, info.ExternalID, info.RawClaims)
	if stderrors.Is(err, service.ErrIdentityConflict) {
		// Another account of the tenant already holds the name. It is not this
		// person's account - an identity that belongs to a user never comes
		// this far - so the new one takes the name with a tag of the
		// identity's own id. An address that is taken stays taken: the second
		// attempt is refused the same way and the error is returned.
		username = socialUsername(info, socialUsernameTag(info))
		user, err = client.CreateUserFromSocial(ctx, tenantID, username, info.Email, displayName,
			info.Provider, info.ExternalID, info.RawClaims)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("create user from social: %w", err)
	}
	// The provider has established that the address is this person's. Record
	// it, as the verification link does for a password account: it is what
	// lets a later sign-in through another provider be matched to this
	// account by address (resolveSocialUser), which only trusts a verified
	// one. The account exists either way; a failure here is logged.
	if info.Email != "" && info.EmailVerified {
		if err := client.MarkEmailVerified(ctx, tenantID, user.ID, info.Email); err != nil {
			slog.Warn("social JIT: record the provider's verified address", "provider", info.Provider, "err", err)
		}
	}
	return user.ID, nil
}

// parkPendingIdentity stores a verified identity that waits for the account
// choice and returns the state the choice is posted with. The sign-in that
// verified it has already consumed its own state; the entry created here
// carries the same OAuth parameters, so the sign-in ends where it started.
func parkPendingIdentity(st *socialState, info *social.UserInfo) string {
	linkState := uuid.New().String()
	socialStates.Set(linkState, &socialState{
		TenantID:        st.TenantID,
		Provider:        st.Provider,
		RedirectURI:     st.RedirectURI,
		OAuth:           st.OAuth,
		PendingIdentity: info,
		CreatedAt:       time.Now(),
	}, socialLinkStateTTL)
	return linkState
}

// renderAccountLinkingPage parks the verified identity (parkPendingIdentity)
// and answers the account-choice page.
func (h *Handler) renderAccountLinkingPage(w http.ResponseWriter, r *http.Request, st *socialState, info *social.UserInfo) {
	linkState := parkPendingIdentity(st, info)

	lang := "en"
	if strings.Contains(strings.ToLower(r.Header.Get("Accept-Language")), "zh") {
		lang = "zh"
	}
	text := accountLinkingMessages[lang]
	provider := socialProviderLabel(st.Provider)
	data := accountLinkingPageData{
		Lang:          lang,
		State:         linkState,
		TenantID:      st.TenantID.String(),
		Email:         info.Email,
		Provider:      provider,
		ProvisionPath: socialProvisionPath,
		T:             text,
	}
	data.T.Heading = fmt.Sprintf(text.HeadingPattern, provider)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := accountLinkingTmpl.Execute(w, data); err != nil {
		// The status line is already sent once the template has written
		// part of the page; the log is what is left.
		slog.Error("social linking: render account page", "err", err)
	}
}

// handleSocialProvision completes a first social sign-in after the account
// choice page.
// POST /api/v1/auth/social/provision with the fields state and action and,
// for a bind, the account's username, its password and mfa_code.
//
//	action=create  create a new account for the pending identity
//	action=bind    bind it to an existing account, after proving control of
//	               that account with its password
//	action=adopt   the device's anonymous session (anonymous.go) becomes the
//	               account: the request carries that session's access token
//	               as a Bearer, and the anonymous user is converted in place
//	               (social_adopt.go)
//
// A successful choice answers {"redirect": <url>}: the code ticket for
// /oauth/authorize, or the legacy redirect with the token in its fragment.
// create and bind send no bearer and are not affected by one; adopt answers
// 401 (invalid_credentials, what bind answers a wrong password) when the
// bearer is missing or does not name a live anonymous user of the tenant,
// and the 409s create and bind give - email_taken, already_linked - with the
// anonymous user left untouched.
func (h *Handler) handleSocialProvision(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		State    string `json:"state"`
		Action   string `json:"action"`
		Username string `json:"username"`
		Password string `json:"password"`
		MFACode  string `json:"mfa_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return
	}

	// The tenant comes from the state entry, never from the request: the
	// entry was created by the callback for this sign-in.
	st, ok := socialStates.Get(req.State)
	if !ok || st.PendingIdentity == nil {
		writeProvisionError(w, http.StatusBadRequest, "invalid_state", "invalid or expired state")
		return
	}
	ctx := tenant.WithContext(r.Context(), &tenant.Context{
		TenantID:       st.TenantID,
		IsolationLevel: tenant.IsolationShared,
	})
	r = r.WithContext(ctx)
	info := st.PendingIdentity

	switch req.Action {
	case "create":
		socialStates.Delete(req.State) // single use, before anything is written
		userID, err := h.createSocialUser(ctx, st.TenantID, info)
		if stderrors.Is(err, service.ErrIdentityConflict) {
			// The address belongs to an account already. That account has not
			// verified the address - or the provider has not - which is why
			// the sign-in was not matched to it, and it cannot be taken over
			// from here: signing in to it is what links.
			writeProvisionError(w, http.StatusConflict, "email_taken", "an account with this email already exists")
			return
		}
		if err != nil {
			slog.Error("social linking: create account", "provider", st.Provider, "err", err)
			writeProvisionError(w, http.StatusInternalServerError, "server_error", "failed to provision user")
			return
		}
		// The account was made for this identity: tie them together, or the
		// next sign-in would ask again. The account exists either way, so a
		// failed link is logged and the sign-in goes on.
		if err := h.linkExternalIdentity(ctx, st.TenantID, userID, info); err != nil {
			slog.Error("social linking: link created account", "provider", st.Provider, "err", err)
		}
		slog.Info("social linking: account created after prompt", "provider", st.Provider, "tenant_id", st.TenantID)
		h.finishSocialProvision(w, r, st, userID)

	case "bind":
		userID, failure := h.authenticateForLinking(r, st.TenantID, req.Username, req.Password, req.MFACode)
		if failure != nil {
			writeSocialLinkFailure(w, failure)
			return
		}
		// The identity can be bound to one user. If it was bound to a
		// different one while this page was open, the sign-in does not
		// continue: the person proved control of one account and must not
		// be handed another.
		if owner, linked := h.externalIdentityOwner(ctx, st.TenantID, info); linked && owner != userID {
			socialStates.Delete(req.State)
			writeProvisionError(w, http.StatusConflict, "already_linked", "this sign-in identity is already linked to another account")
			return
		}
		// The link is the point of this action: without it the person would
		// be asked again next time, so it is not reported as a success.
		if err := h.linkExternalIdentity(ctx, st.TenantID, userID, info); err != nil {
			slog.Error("social linking: bind identity", "provider", st.Provider, "err", err)
			writeProvisionError(w, http.StatusInternalServerError, "server_error", "failed to link the identity")
			return
		}
		socialStates.Delete(req.State)
		h.publishAuditEvent("user.social_link", "success", st.TenantID, userID)
		h.finishSocialProvision(w, r, st, userID)

	case "adopt":
		h.adoptAtProvision(w, r, st, req.State)

	default:
		writeProvisionError(w, http.StatusBadRequest, "invalid_request", "unknown action")
	}
}

// finishSocialProvision ends the sign-in the way the callback does, but
// hands the continuation URL to the page as JSON instead of redirecting: the
// page's script navigates there.
func (h *Handler) finishSocialProvision(w http.ResponseWriter, r *http.Request, st *socialState, userID uuid.UUID) {
	redirectURL, err := h.socialSignInRedirect(r.Context(), st, userID, st.Provider)
	if err != nil {
		slog.Error("social linking: finish sign-in", "provider", st.Provider, "err", err)
		var si *socialSignInError
		if stderrors.As(err, &si) {
			writeProvisionError(w, si.Status, "server_error", si.Message)
			return
		}
		writeProvisionError(w, http.StatusInternalServerError, "server_error", "failed to issue token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"redirect": redirectURL})
}

// writeProvisionError answers the account-linking page. Beside the usual
// error text it carries a stable error_code, which the page maps to its own
// wording in the reader's language.
func writeProvisionError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": msg, "error_code": code})
}

// socialLinkFailure is why the password sign-in of a "bind" did not succeed.
type socialLinkFailure struct {
	Status      int    // HTTP status the provision endpoint answers with
	Code        string // what the page maps to a message
	Message     string
	MFARequired bool
}

func writeSocialLinkFailure(w http.ResponseWriter, f *socialLinkFailure) {
	if f.MFARequired {
		writeJSON(w, f.Status, map[string]any{
			"error": f.Message, "error_code": f.Code, "mfa_required": true,
		})
		return
	}
	writeProvisionError(w, f.Status, f.Code, f.Message)
}

// authenticateForLinking proves control of an existing account by running
// the ordinary password login (verifyCredentials) on the same request: same
// tenant, client address and user agent. Its answer is captured and mapped;
// on success the returned user is the one that just signed in.
func (h *Handler) authenticateForLinking(r *http.Request, tenantID uuid.UUID, username, password, mfaCode string) (uuid.UUID, *socialLinkFailure) {
	if h.socialLinkAuthenticator != nil {
		userID, status, code := h.socialLinkAuthenticator(r.Context(), tenantID, username, password, mfaCode)
		if status == http.StatusOK {
			return userID, nil
		}
		return uuid.Nil, &socialLinkFailure{
			Status: status, Code: code, Message: code, MFARequired: code == "mfa_required",
		}
	}

	body, err := json.Marshal(loginRequest{
		Username: username, Password: password, MFACode: mfaCode, TenantID: tenantID.String(),
	})
	if err != nil {
		return uuid.Nil, &socialLinkFailure{Status: http.StatusInternalServerError, Code: "server_error", Message: "failed to verify credentials"}
	}
	inner := r.Clone(r.Context())
	inner.Method = http.MethodPost
	inner.URL = &url.URL{Path: "/api/v1/auth/verify", RawQuery: r.URL.RawQuery}
	inner.RequestURI = "/api/v1/auth/verify"
	inner.Body = io.NopCloser(bytes.NewReader(body))
	inner.ContentLength = int64(len(body))
	inner.Header.Set("Content-Type", "application/json")
	inner.Header.Set("Content-Length", strconv.Itoa(len(body)))
	inner.Header.Del("Content-Encoding")

	rec := &socialLinkCapture{header: make(http.Header)}
	h.verifyCredentials(rec, inner)

	var resp struct {
		UserID string `json:"user_id"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.body.Bytes(), &resp)

	switch {
	case rec.status == http.StatusOK && resp.UserID != "":
		userID, err := uuid.Parse(resp.UserID)
		if err != nil {
			return uuid.Nil, &socialLinkFailure{Status: http.StatusInternalServerError, Code: "server_error", Message: "invalid user id from login"}
		}
		return userID, nil
	case rec.status == http.StatusForbidden && strings.EqualFold(resp.Error.Message, "MFA required"):
		return uuid.Nil, &socialLinkFailure{Status: http.StatusForbidden, Code: "mfa_required", Message: "MFA required", MFARequired: true}
	case rec.status == http.StatusForbidden && strings.Contains(strings.ToLower(resp.Error.Message), "email verification"):
		return uuid.Nil, &socialLinkFailure{Status: http.StatusForbidden, Code: "email_not_verified", Message: "email verification required"}
	case rec.status == http.StatusUnauthorized && strings.Contains(strings.ToLower(resp.Error.Message), "mfa"):
		return uuid.Nil, &socialLinkFailure{Status: http.StatusUnauthorized, Code: "invalid_mfa", Message: "invalid MFA code"}
	case rec.status == http.StatusUnauthorized:
		// A wrong password - or no password at all. An account that a social
		// sign-in made has none, so no password of the person's can ever prove
		// it; the check above has already charged it a failed sign-in, which is
		// taken back. Said plainly, the person is not sent to try again.
		if h.bindAccountHasNoPassword(r.Context(), tenantID, username) {
			if err := h.authSvc.ResetFailedLogins(r.Context(), tenantID, username); err != nil {
				slog.Warn("social linking: take back the failed sign-in of an account without a password", "err", err)
			}
			return uuid.Nil, &socialLinkFailure{Status: http.StatusBadRequest, Code: "password_not_set", Message: "this account has no password"}
		}
		return uuid.Nil, &socialLinkFailure{Status: http.StatusUnauthorized, Code: "invalid_credentials", Message: "invalid credentials"}
	case rec.status == http.StatusLocked:
		return uuid.Nil, &socialLinkFailure{Status: http.StatusLocked, Code: "account_locked", Message: "account locked"}
	case rec.status == http.StatusTooManyRequests:
		return uuid.Nil, &socialLinkFailure{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "too many login attempts"}
	}
	return uuid.Nil, &socialLinkFailure{Status: http.StatusInternalServerError, Code: "server_error", Message: "failed to verify credentials"}
}

// bindAccountHasNoPassword reports whether the tenant has a live account by
// this identifier - its username or its address - that has no enabled password
// credential, as a social sign-in leaves it. An identifier that names no
// account answers false: the ordinary password check then answers for it, as
// for any wrong guess.
func (h *Handler) bindAccountHasNoPassword(ctx context.Context, tenantID uuid.UUID, identifier string) bool {
	if h.socialPasswordlessAccount != nil {
		return h.socialPasswordlessAccount(ctx, tenantID, identifier)
	}
	if h.pool == nil {
		return false
	}
	// The account tables are under row-level security: the transaction names
	// the tenant (beginTenantTx).
	tx, err := h.beginTenantTx(ctx, tenantID)
	if err != nil {
		slog.Warn("social linking: open tenant transaction", "err", err)
		return false
	}
	defer tx.Rollback(ctx)
	var secret *string
	err = tx.QueryRow(ctx,
		`SELECT c.secret FROM users u
		 LEFT JOIN credentials c
		   ON c.tenant_id = u.tenant_id AND c.identifier = u.username
		  AND c.type = 'password' AND c.enabled = true
		 WHERE u.tenant_id = $1 AND u.deleted_at IS NULL
		   AND (u.username = $2 OR lower(u.email) = lower($2))
		 ORDER BY (u.username = $2) DESC LIMIT 1`,
		tenantID, identifier).Scan(&secret)
	if err != nil {
		return false
	}
	return secret == nil || *secret == ""
}

// socialLinkCapture records what a handler writes, so that a handler can be
// run as a function and its answer parsed (see authenticateForLinking).
type socialLinkCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *socialLinkCapture) Header() http.Header { return c.header }

func (c *socialLinkCapture) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(b)
}

func (c *socialLinkCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

// externalIdentityOwner returns the user a provider identity is bound to in
// the tenant, if any. An account that was deleted is not an owner: the person
// signing in with its identity starts over (create, or bind to an account).
func (h *Handler) externalIdentityOwner(ctx context.Context, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, bool) {
	tx, err := h.beginTenantTx(ctx, tenantID)
	if err != nil {
		slog.Warn("social linking: open tenant transaction", "err", err)
		return uuid.Nil, false
	}
	defer tx.Rollback(ctx)
	owner, linked, err := externalIdentityOwnerInTx(ctx, tx, tenantID, info)
	if err != nil {
		slog.Warn("social linking: read the owner of the identity", "provider", info.Provider, "err", err)
		return uuid.Nil, false
	}
	return owner, linked
}

// externalIdentityOwnerInTx is externalIdentityOwner on an open transaction
// that names the tenant (beginTenantTx). A read that fails is returned, so
// a caller that writes in the same transaction can refuse instead of
// reading "nobody" from an error.
func externalIdentityOwnerInTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, info *social.UserInfo) (uuid.UUID, bool, error) {
	var userIDStr string
	err := tx.QueryRow(ctx,
		`SELECT user_id::text FROM user_external_identities
		 WHERE provider = $1 AND external_id = $2
		 AND user_id IN (SELECT id FROM users WHERE tenant_id = $3 AND deleted_at IS NULL)`,
		info.Provider, info.ExternalID, tenantID).Scan(&userIDStr)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("read the owner of the identity: %w", err)
	}
	id, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("identity owner id %q: %w", userIDStr, err)
	}
	return id, true, nil
}

// socialProviderLabel names a provider the way a reader recognises it.
func socialProviderLabel(provider string) string {
	switch strings.ToLower(provider) {
	case "apple":
		return "Apple"
	case "github":
		return "GitHub"
	case "gitlab":
		return "GitLab"
	case "linkedin":
		return "LinkedIn"
	case "microsoft":
		return "Microsoft"
	case "wechat":
		return "WeChat"
	case "qq":
		return "QQ"
	case "dingtalk":
		return "DingTalk"
	case "feishu":
		return "Feishu"
	case "douyin":
		return "Douyin"
	case "weibo":
		return "Weibo"
	}
	if provider == "" {
		return ""
	}
	return strings.ToUpper(provider[:1]) + provider[1:]
}

// accountLinkingText is the wording of the account-choice page. HeadingPattern
// takes the provider name.
type accountLinkingText struct {
	Title          string
	HeadingPattern string
	Intro          string
	CreateButton   string
	BindTitle      string
	BindBody       string
	Username       string
	Password       string
	MFA            string
	BindButton     string
	ErrGeneric     string
	ErrCredentials string
	ErrMFA         string
	ErrLocked      string
	ErrRate        string
	ErrConflict    string
	ErrEmailTaken  string
	ErrNoPassword  string
	ErrNotVerified string
	ErrExpired     string
	ErrNetwork     string
	Heading        string // filled in per request
}

var accountLinkingMessages = map[string]accountLinkingText{
	"en": {
		Title:          "Choose an account",
		HeadingPattern: "First sign-in with %s",
		Intro:          "This is the first time this identity signs in here. No account is created until you choose.",
		CreateButton:   "Create a new account",
		BindTitle:      "Already have an account?",
		BindBody:       "Sign in once with your username and password. From then on, both ways lead to the same account.",
		Username:       "Username",
		Password:       "Password",
		MFA:            "Authenticator code",
		BindButton:     "Sign in and link",
		ErrGeneric:     "Something went wrong. Please try again.",
		ErrCredentials: "Wrong username or password.",
		ErrMFA:         "Wrong authenticator code.",
		ErrLocked:      "This account is locked. Use \"Forgot password\" or contact an administrator.",
		ErrRate:        "Too many attempts. Try again later.",
		ErrConflict:    "This sign-in identity is already linked to another account.",
		ErrEmailTaken:  "An account with this email already exists. Sign in to it to link this sign-in identity.",
		ErrNoPassword:  "This account has no password. Sign in to it the way you created it, with its provider.",
		ErrNotVerified: "This account's email is not verified yet. Verify it first, then link.",
		ErrExpired:     "This page has expired. Start the sign-in again.",
		ErrNetwork:     "Network error. Please try again.",
	},
	"zh": {
		Title:          "选择账号",
		HeadingPattern: "首次使用 %s 登录",
		Intro:          "这个身份第一次在这里登录。在你选择之前，不会创建任何账号。",
		CreateButton:   "创建新账号",
		BindTitle:      "已有账号？",
		BindBody:       "用原来的用户名和密码登录一次。之后两种方式进入的都是同一个账号。",
		Username:       "用户名",
		Password:       "密码",
		MFA:            "两步验证码",
		BindButton:     "登录并绑定",
		ErrGeneric:     "出了点问题，请重试。",
		ErrCredentials: "用户名或密码不正确。",
		ErrMFA:         "两步验证码不正确。",
		ErrLocked:      "该账号已被锁定。请使用「忘记密码」或联系管理员。",
		ErrRate:        "尝试次数过多，请稍后再试。",
		ErrConflict:    "这个登录身份已经绑定到另一个账号。",
		ErrEmailTaken:  "已有账号使用这个邮箱。请登录该账号来完成绑定。",
		ErrNoPassword:  "该账号没有密码。请用创建它时的登录方式（如 Apple）登录。",
		ErrNotVerified: "该账号的邮箱还没有验证。请先验证邮箱，再来绑定。",
		ErrExpired:     "页面已过期，请重新开始登录。",
		ErrNetwork:     "网络出错，请重试。",
	},
}

type accountLinkingPageData struct {
	Lang          string
	State         string
	TenantID      string
	Email         string
	Provider      string
	ProvisionPath string
	T             accountLinkingText
}

// accountLinkingTmpl is the account-choice page. It is self-contained: the
// gateway's content security policy allows inline script and style, so no
// static assets are needed for this one page.
var accountLinkingTmpl = template.Must(template.New("linking").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<title>{{.T.Title}}</title>
<style>
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#f4f5f7;color:#1d2129;font:16px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",sans-serif}
main{box-sizing:border-box;width:100%;max-width:420px;margin:24px;padding:32px 28px;background:#fff;border-radius:14px;box-shadow:0 8px 30px rgba(0,0,0,.09)}
h1{font-size:22px;margin:0 0 6px}h2{font-size:17px;margin:0 0 6px}
p{margin:0 0 14px;color:#5c6370}
.email{font-weight:600;color:#1d2129;word-break:break-all}
button{box-sizing:border-box;width:100%;padding:12px 14px;border:0;border-radius:9px;font:inherit;font-weight:600;cursor:pointer}
button:disabled{opacity:.6;cursor:default}
hr{border:0;border-top:1px solid #e6e8eb;margin:24px 0}
label{display:block;margin:0 0 10px;font-size:14px;color:#3b414d}
input{box-sizing:border-box;width:100%;margin-top:4px;padding:11px 12px;border:1px solid #cfd3da;border-radius:9px;font:inherit;background:#fff;color:inherit}
input:focus{outline:2px solid #111;outline-offset:1px}
#err{min-height:22px;margin:10px 0 0;color:#c62828;font-size:14px}
@media (prefers-color-scheme:dark){body{background:#111;color:#e8eaed}main{background:#1d2129;box-shadow:none}p,label{color:#aeb4bf}.email{color:#e8eaed}input{background:#111;border-color:#3b414d}hr{border-color:#3b414d}#err{color:#ef9a9a}}
</style></head>
<body data-state="{{.State}}" data-tenant="{{.TenantID}}">
<main>
<h1>{{.T.Heading}}</h1>
<p>{{.T.Intro}}</p>
<p class="email">{{.Email}}</p>
<button id="create" type="button">{{.T.CreateButton}}</button>
<hr>
<h2>{{.T.BindTitle}}</h2>
<p>{{.T.BindBody}}</p>
<form id="bind" autocomplete="on">
<label>{{.T.Username}}<input id="username" autocomplete="username" required></label>
<label>{{.T.Password}}<input id="password" type="password" autocomplete="current-password" required></label>
<label id="mfaRow" hidden>{{.T.MFA}}<input id="mfa" autocomplete="one-time-code" inputmode="numeric"></label>
<button id="bindBtn" type="submit">{{.T.BindButton}}</button>
</form>
<p id="err" role="alert"></p>
</main>
<script>
(function () {
  var body = document.body, err = document.getElementById('err');
  var createBtn = document.getElementById('create'), bindBtn = document.getElementById('bindBtn');
  var messages = {
    invalid_credentials: '{{.T.ErrCredentials}}',
    invalid_mfa: '{{.T.ErrMFA}}',
    account_locked: '{{.T.ErrLocked}}',
    rate_limited: '{{.T.ErrRate}}',
    already_linked: '{{.T.ErrConflict}}',
    email_taken: '{{.T.ErrEmailTaken}}',
    password_not_set: '{{.T.ErrNoPassword}}',
    email_not_verified: '{{.T.ErrNotVerified}}',
    invalid_state: '{{.T.ErrExpired}}'
  };
  function fail(code) {
    err.textContent = messages[code] || '{{.T.ErrGeneric}}';
  }
  function send(payload, done) {
    createBtn.disabled = true; bindBtn.disabled = true; err.textContent = '';
    fetch('{{.ProvisionPath}}', {
      method: 'POST',
      credentials: 'same-origin',
      headers: {'Content-Type': 'application/json', 'X-Tenant-ID': body.dataset.tenant},
      body: JSON.stringify(payload)
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) { return {status: r.status, body: j}; });
    }).then(done).catch(function () {
      fail('network_error');
      createBtn.disabled = false; bindBtn.disabled = false;
    });
  }
  createBtn.addEventListener('click', function () {
    send({state: body.dataset.state, action: 'create'}, function (r) {
      if (r.status === 200 && r.body.redirect) { location.assign(r.body.redirect); return; }
      fail(r.body && r.body.error_code);
      createBtn.disabled = false; bindBtn.disabled = false;
    });
  });
  document.getElementById('bind').addEventListener('submit', function (e) {
    e.preventDefault();
    var payload = {
      state: body.dataset.state, action: 'bind',
      username: document.getElementById('username').value,
      password: document.getElementById('password').value
    };
    var mfaRow = document.getElementById('mfaRow');
    if (!mfaRow.hidden) { payload.mfa_code = document.getElementById('mfa').value; }
    send(payload, function (r) {
      if (r.status === 200 && r.body.redirect) { location.assign(r.body.redirect); return; }
      if (r.status === 403 && r.body.mfa_required) {
        mfaRow.hidden = false; document.getElementById('mfa').focus();
        bindBtn.disabled = false; createBtn.disabled = false; err.textContent = '';
        return;
      }
      fail(r.body && r.body.error_code);
      createBtn.disabled = false; bindBtn.disabled = false;
    });
  });
})();
</script>
</body></html>
`))
