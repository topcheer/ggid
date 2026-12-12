package server

// Remembered consent on /oauth/authorize: a persisted grant for the
// authenticated (tenant, user, client) that covers every requested scope
// skips the consent screen (browser page and consent_required JSON alike);
// prompt=consent, an extra scope, another client, a withdrawn grant, a
// failing store or no store at all still ask. Approving persists the grant.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ggid/ggid/services/oauth/internal/conf"
	"github.com/ggid/ggid/services/oauth/internal/domain"
	"github.com/ggid/ggid/services/oauth/internal/service"
	"github.com/google/uuid"
)

const (
	rmTenantID   = "11111111-1111-1111-1111-111111111111"
	rmClientID   = "rm-client"
	rmRedirect   = "https://app.example.com/cb"
	rmBasicScope = "openid profile email"
	rmFullScope  = "openid profile email offline_access"
)

// fakeConsentStore is an in-memory service.ConsentStore keyed by client_id.
type fakeConsentStore struct {
	mu            sync.Mutex
	grants        map[string]*service.ConsentRecord // client_id -> active grant
	getErr        error
	saveErr       error
	withdrawErr   error
	getCalls      int
	lastGetClient string
	saved         []*service.ConsentRecord
	withdrawn     []string // "key|scope"
}

func newFakeConsentStore(scopes ...string) *fakeConsentStore {
	f := &fakeConsentStore{grants: map[string]*service.ConsentRecord{}}
	if len(scopes) > 0 {
		f.grants[rmClientID] = &service.ConsentRecord{
			TenantID: uuid.MustParse(rmTenantID), UserID: uuid.MustParse(rmUserID), ClientID: rmClientID, Scopes: scopes,
		}
	}
	return f
}

const rmUserID = "22222222-2222-2222-2222-222222222222"

func (f *fakeConsentStore) Get(_ context.Context, _, _ uuid.UUID, clientID string) (*service.ConsentRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getCalls++
	f.lastGetClient = clientID
	if f.getErr != nil {
		return nil, f.getErr
	}
	rec := f.grants[clientID]
	if rec == nil {
		return nil, nil
	}
	cp := *rec
	cp.Scopes = append([]string(nil), rec.Scopes...)
	return &cp, nil
}

func (f *fakeConsentStore) Save(_ context.Context, rec *service.ConsentRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	// Mirrors the SQL: union with the active grant for the same client.
	union := map[string]bool{}
	var scopes []string
	if existing := f.grants[rec.ClientID]; existing != nil {
		scopes = append(scopes, existing.Scopes...)
	}
	scopes = append(scopes, rec.Scopes...)
	var out []string
	for _, sc := range scopes {
		if sc != "" && !union[sc] {
			union[sc] = true
			out = append(out, sc)
		}
	}
	f.grants[rec.ClientID] = &service.ConsentRecord{TenantID: rec.TenantID, UserID: rec.UserID, ClientID: rec.ClientID, Scopes: out}
	f.saved = append(f.saved, rec)
	return nil
}

func (f *fakeConsentStore) Delete(_ context.Context, _, _ uuid.UUID, clientID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.grants, clientID)
	return nil
}

func (f *fakeConsentStore) Withdraw(_ context.Context, _, _ uuid.UUID, key, scope string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.withdrawErr != nil {
		return f.withdrawErr
	}
	f.withdrawn = append(f.withdrawn, key+"|"+scope)
	if scope == "" {
		delete(f.grants, key)
		return nil
	}
	if g := f.grants[key]; g != nil {
		var kept []string
		for _, sc := range g.Scopes {
			if sc != scope {
				kept = append(kept, sc)
			}
		}
		if len(kept) == 0 {
			delete(f.grants, key)
		} else {
			g.Scopes = kept
		}
	}
	return nil
}

func (f *fakeConsentStore) EnsureSchema(context.Context) error { return nil }

func useConsentStore(t *testing.T, store service.ConsentStore) {
	t.Helper()
	orig := consentStoreVar
	consentStoreVar = store
	t.Cleanup(func() { consentStoreVar = orig })
}

// rmHandler builds the full mux with one confidential client whose registered
// scopes are clientScopes (nil = "no scopes configured" = everything goes).
func rmHandler(t *testing.T, clientScopes []string) http.Handler {
	t.Helper()
	client := &domain.OAuthClient{
		ID: uuid.New(), TenantID: uuid.MustParse(rmTenantID), ClientID: rmClientID, Name: "Remember Me App",
		Type: domain.ClientTypeConfidential, Enabled: true,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		RedirectURIs:            []string{rmRedirect},
		Scopes:                  clientScopes,
		TokenEndpointAuthMethod: "client_secret_basic",
	}
	return buildHandler(newTestOAuthService([]*domain.OAuthClient{client}), &conf.Config{}, nil, nil, nil, nil)
}

type rmResult struct {
	*httptest.ResponseRecorder
	body string
	loc  string
}

func (r rmResult) isConsentPage() bool {
	return strings.Contains(r.body, "<h1>GGID 授权</h1>")
}

func (r rmResult) isConsentJSON() bool {
	var got map[string]any
	return json.Unmarshal([]byte(r.body), &got) == nil && got["status"] == "consent_required"
}

func (r rmResult) isCodeRedirect() bool {
	return r.Code == http.StatusFound && strings.HasPrefix(r.loc, rmRedirect+"?code=") && strings.HasSuffix(r.loc, "&state=s1")
}

func (r rmResult) describe() string {
	kind := "other"
	switch {
	case r.isConsentPage():
		kind = "consent-page"
	case r.isConsentJSON():
		kind = "consent_required-json"
	case r.isCodeRedirect():
		kind = "code-redirect"
	case strings.Contains(r.body, `id="pwForm"`):
		kind = "login-page"
	}
	return kind + " status=" + strconv.Itoa(r.Code)
}

type rmFlow struct {
	name, accept string
}

var rmFlows = []rmFlow{
	{"browser", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"},
	{"json", "application/json"},
}

// rmAuthorize issues an authenticated authorize request for rmClientID.
func rmAuthorize(t *testing.T, h http.Handler, accept, scope, extraQuery string) rmResult {
	t.Helper()
	t.Setenv("GGID_INTERNAL_SECRET", "unit-test-consent-secret")
	q := url.Values{
		"client_id":     {rmClientID},
		"redirect_uri":  {rmRedirect},
		"response_type": {"code"},
		"scope":         {scope},
		"state":         {"s1"},
	}
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode()+extraQuery, nil)
	req.Header.Set("X-Tenant-ID", rmTenantID)
	req.Header.Set("X-User-ID", rmUserID)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return rmResult{ResponseRecorder: w, body: w.Body.String(), loc: w.Header().Get("Location")}
}

func rmConsentToken(t *testing.T, scope string) string {
	t.Helper()
	t.Setenv("GGID_INTERNAL_SECRET", "unit-test-consent-secret")
	// Tokens embed a second-resolution expiry, so the same (client, user,
	// scope) issued within one second is the same string - and the
	// package-level one-time-use registry would reject it across tests.
	usedConsentTokens.Range(func(k, _ any) bool { usedConsentTokens.Delete(k); return true })
	tok := issueConsentToken(rmClientID, rmUserID, scope)
	if tok == "" {
		t.Fatal("issueConsentToken returned empty (secret unset?)")
	}
	return tok
}

func requireCodeRedirect(t *testing.T, r rmResult, msg string) {
	t.Helper()
	if !r.isCodeRedirect() {
		t.Fatalf("%s: want code redirect, got %s body=%s", msg, r.describe(), r.body)
	}
}

func requireConsent(t *testing.T, r rmResult, flow rmFlow, msg string) {
	t.Helper()
	if flow.name == "browser" {
		if !r.isConsentPage() {
			t.Fatalf("%s: want hosted consent page, got %s body=%s", msg, r.describe(), r.body)
		}
	} else if !r.isConsentJSON() {
		t.Fatalf("%s: want consent_required JSON, got %s body=%s", msg, r.describe(), r.body)
	}
}

// Requirement 5: nil pool / no store -> exactly the old behaviour.
func TestAuthorize_NoStore_AlwaysAsks(t *testing.T) {
	h := rmHandler(t, nil)
	for _, flow := range rmFlows {
		r := rmAuthorize(t, h, flow.accept, rmFullScope, "")
		requireConsent(t, r, flow, flow.name)
	}
	// Basic scopes never needed consent and still do not.
	requireCodeRedirect(t, rmAuthorize(t, h, "", rmBasicScope, ""), "basic scopes")
}

// Requirement 1/8: a remembered grant that covers the request skips the
// consent page (browser) and the consent_required JSON (API), producing the
// same code redirect a valid consent token would.
func TestAuthorize_RememberedGrantSkipsConsent(t *testing.T) {
	h := rmHandler(t, []string{"openid", "profile", "email", "offline_access", "address"})
	store := newFakeConsentStore("openid", "profile", "email", "offline_access")
	useConsentStore(t, store)
	for _, flow := range rmFlows {
		r := rmAuthorize(t, h, flow.accept, rmFullScope, "")
		requireCodeRedirect(t, r, flow.name)
		if strings.Contains(r.body, "consent_required") || strings.Contains(r.body, "GGID 授权") {
			t.Fatalf("%s: consent artefacts leaked into a remembered-consent response: %s", flow.name, r.body)
		}
	}
	if store.getCalls != 2 {
		t.Fatalf("store consulted once per request, got %d", store.getCalls)
	}
	if store.lastGetClient != rmClientID {
		t.Fatalf("lookup keyed by the request's client, got %q", store.lastGetClient)
	}
}

func TestAuthorize_RememberedGrant_ExtraScopeRequiresConsent(t *testing.T) {
	h := rmHandler(t, []string{"openid", "profile", "email", "offline_access"})
	useConsentStore(t, newFakeConsentStore("openid", "profile", "email"))
	for _, flow := range rmFlows {
		requireConsent(t, rmAuthorize(t, h, flow.accept, rmFullScope, ""), flow, flow.name)
	}
}

func TestAuthorize_RememberedGrant_PromptConsentForcesConsent(t *testing.T) {
	h := rmHandler(t, nil)
	store := newFakeConsentStore("openid", "profile", "email", "offline_access")
	useConsentStore(t, store)
	for _, flow := range rmFlows {
		requireConsent(t, rmAuthorize(t, h, flow.accept, rmFullScope, "&prompt=consent"), flow, flow.name)
	}
	if store.getCalls != 0 {
		t.Fatalf("prompt=consent must not consult the store, got %d lookups", store.getCalls)
	}
}

func TestAuthorize_RememberedGrant_OtherClientNeverSatisfies(t *testing.T) {
	h := rmHandler(t, nil)
	store := newFakeConsentStore()
	store.grants["someone-else"] = &service.ConsentRecord{ClientID: "someone-else", Scopes: []string{"openid", "profile", "email", "offline_access", "*"}}
	useConsentStore(t, store)
	for _, flow := range rmFlows {
		requireConsent(t, rmAuthorize(t, h, flow.accept, rmFullScope, ""), flow, flow.name)
	}
}

func TestAuthorize_RememberedGrant_WithdrawnAsksAgain(t *testing.T) {
	h := rmHandler(t, nil)
	store := newFakeConsentStore("openid", "profile", "email", "offline_access")
	useConsentStore(t, store)
	requireCodeRedirect(t, rmAuthorize(t, h, "", rmFullScope, ""), "before withdrawal")

	// What a user withdrawal does to the canonical store: active grant gone.
	if err := store.Delete(context.Background(), uuid.MustParse(rmTenantID), uuid.MustParse(rmUserID), rmClientID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for _, flow := range rmFlows {
		requireConsent(t, rmAuthorize(t, h, flow.accept, rmFullScope, ""), flow, "after withdrawal/"+flow.name)
	}
	// Narrowed withdrawal: only the removed scope needs consent again.
	store.grants[rmClientID] = &service.ConsentRecord{ClientID: rmClientID, Scopes: []string{"openid", "profile", "email", "offline_access"}}
	if err := store.Withdraw(context.Background(), uuid.MustParse(rmTenantID), uuid.MustParse(rmUserID), rmClientID, "offline_access"); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	requireConsent(t, rmAuthorize(t, h, "application/json", rmFullScope, ""), rmFlows[1], "scope withdrawn/full request")
	// The scopes that were NOT withdrawn are still remembered.
	requireCodeRedirect(t, rmAuthorize(t, h, "application/json", rmBasicScope, ""), "unwithdrawn scopes unaffected")
}

// Requirement 2/8: approving (signed consent token presented) persists the
// grant - only the scopes actually granted - and the next authorize is
// remembered.
func TestAuthorize_ApprovalPersistsGrant(t *testing.T) {
	h := rmHandler(t, []string{"openid", "profile", "email", "offline_access", "address"})
	store := newFakeConsentStore()
	useConsentStore(t, store)

	// The user "approves" a request that also asks for a privileged and an
	// unregistered scope: neither ever reaches a token, so neither is stored.
	requested := rmFullScope + " admin not-registered"
	tok := rmConsentToken(t, requested)
	requireCodeRedirect(t, rmAuthorize(t, h, "application/json", requested, "&consent="+url.QueryEscape(tok)), "approval")
	if len(store.saved) != 1 {
		t.Fatalf("approval must persist exactly one grant, got %d", len(store.saved))
	}
	got := store.saved[0]
	if got.ClientID != rmClientID || got.TenantID != uuid.MustParse(rmTenantID) || got.UserID != uuid.MustParse(rmUserID) {
		t.Fatalf("grant keyed by authenticated tenant/user + client, got %+v", got)
	}
	if strings.Join(got.Scopes, " ") != rmFullScope {
		t.Fatalf("persisted scopes = %v, want exactly the granted %q", got.Scopes, rmFullScope)
	}

	// Second authorize for the same scopes: no consent, both flows.
	for _, flow := range rmFlows {
		requireCodeRedirect(t, rmAuthorize(t, h, flow.accept, rmFullScope, ""), "remembered/"+flow.name)
	}
	// A wider request still asks (nothing outside the grant is ever implied).
	requireConsent(t, rmAuthorize(t, h, "application/json", rmFullScope+" address", ""), rmFlows[1], "wider request")

	// prompt=consent with an explicit fresh approval still proceeds.
	tok2 := rmConsentToken(t, rmFullScope)
	requireCodeRedirect(t, rmAuthorize(t, h, "application/json", rmFullScope, "&prompt=consent&consent="+url.QueryEscape(tok2)), "forced re-approval")
}

// Fail safe: the store blowing up must ask for consent (never 500, never a
// silent pass), and a failed save must not block the approval itself.
func TestAuthorize_StoreErrorsFailSafe(t *testing.T) {
	h := rmHandler(t, nil)
	store := newFakeConsentStore("openid", "profile", "email", "offline_access")
	store.getErr = context.DeadlineExceeded
	useConsentStore(t, store)
	for _, flow := range rmFlows {
		requireConsent(t, rmAuthorize(t, h, flow.accept, rmFullScope, ""), flow, "get error/"+flow.name)
	}

	// A store that cannot save must not block the approval itself ...
	fresh := newFakeConsentStore()
	fresh.saveErr = context.DeadlineExceeded
	useConsentStore(t, fresh)
	tok := rmConsentToken(t, rmFullScope)
	requireCodeRedirect(t, rmAuthorize(t, h, "application/json", rmFullScope, "&consent="+url.QueryEscape(tok)), "save error must not block approval")
	// ... but nothing was remembered, so the next request asks again.
	requireConsent(t, rmAuthorize(t, h, "application/json", rmFullScope, ""), rmFlows[1], "nothing remembered after save error")
	if len(fresh.saved) != 0 {
		t.Fatalf("a failed save must not be reported as stored, got %v", fresh.saved)
	}
}

// Requirement 7: no authenticated user -> login page, and the grant store is
// never consulted (an anonymous caller cannot probe whether a grant exists).
func TestAuthorize_UnauthenticatedNeverConsultsConsentStore(t *testing.T) {
	h := rmHandler(t, nil)
	store := newFakeConsentStore("openid", "profile", "email", "offline_access")
	useConsentStore(t, store)

	t.Setenv("GGID_INTERNAL_SECRET", "unit-test-consent-secret")
	q := url.Values{
		"client_id": {"rm-client"}, "redirect_uri": {rmRedirect}, "response_type": {"code"},
		"scope": {rmFullScope}, "state": {"s1"}, "consent": {issueConsentToken(rmClientID, rmUserID, rmFullScope)},
	}
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil)
	req.Header.Set("X-Tenant-ID", rmTenantID)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `id="pwForm"`) {
		t.Fatalf("anonymous authorize must render the login page, got %d body=%s", w.Code, body)
	}
	if strings.Contains(body, "GGID 授权") || strings.Contains(body, "consent_required") {
		t.Fatal("consent decision must not be reachable without authentication")
	}
	if store.getCalls != 0 {
		t.Fatalf("consent store consulted %d times for an anonymous request", store.getCalls)
	}
}

// Requirement 3: DELETE /api/v1/oauth/consent/{id} withdraws the canonical
// consent_records grant authorize consults (keyed by id or client_id,
// narrowed by ?scope= like the cascade), and reports failure honestly.
func TestConsentRevoke_WithdrawsRememberedGrant(t *testing.T) {
	orig := mapRepoVar
	mapRepoVar = newOAuthMapRepo(nil)
	t.Cleanup(func() { mapRepoVar = orig })

	store := newFakeConsentStore("openid", "profile", "email", "offline_access")
	useConsentStore(t, store)

	do := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, target, nil)
		req.Header.Set("X-User-ID", rmUserID)
		req.Header.Set("X-Tenant-ID", rmTenantID)
		w := httptest.NewRecorder()
		handleConsentRevoke(w, req, nil)
		return w
	}

	w := do("/api/v1/oauth/consent/" + rmClientID + "?scope=offline_access")
	if w.Code != http.StatusOK {
		t.Fatalf("scoped revoke: want 200, got %d body=%s", w.Code, w.Body.String())
	}
	if len(store.withdrawn) != 1 || store.withdrawn[0] != rmClientID+"|offline_access" {
		t.Fatalf("scoped revoke must withdraw exactly that scope from the canonical store, got %v", store.withdrawn)
	}

	w = do("/api/v1/oauth/consent/" + rmClientID)
	if w.Code != http.StatusOK {
		t.Fatalf("full revoke: want 200, got %d body=%s", w.Code, w.Body.String())
	}
	if len(store.withdrawn) != 2 || store.withdrawn[1] != rmClientID+"|" {
		t.Fatalf("full revoke must withdraw the whole grant, got %v", store.withdrawn)
	}

	// A failed withdrawal must not claim "revoked": the grant still stands.
	store2 := newFakeConsentStore("openid")
	store2.withdrawErr = context.DeadlineExceeded
	useConsentStore(t, store2)
	if w := do("/api/v1/oauth/consent/" + rmClientID); w.Code != http.StatusInternalServerError {
		t.Fatalf("withdraw failure: want 500, got %d body=%s", w.Code, w.Body.String())
	}
}
