package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ggid/ggid/pkg/social"
	"github.com/google/uuid"
)

// Connectors per app (docs/design/social-connectors-per-app.md): the rule,
// and each place a sign-in resolves a connector by it.

func TestResolveSocialConfig_TheRule(t *testing.T) {
	tenantCfg := &socialLoginConfig{ClientID: "tenant-idp"}
	appCfg := &socialLoginConfig{ClientID: "app-idp"}
	tenantID := uuid.New()

	// newHandler wires the two levels; tenantCalls counts the tenant lookups.
	newHandler := func(app func() (*socialLoginConfig, bool, error), tenantCalls *int) *Handler {
		return &Handler{
			clientSocialConfigLoader: func(context.Context, uuid.UUID, string, string) (*socialLoginConfig, bool, error) {
				return app()
			},
			socialConfigLoader: func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) {
				*tenantCalls++
				return tenantCfg, nil
			},
		}
	}
	resolve := func(t *testing.T, h *Handler, clientID string) (*socialLoginConfig, socialConfigScope, error) {
		t.Helper()
		cfg, scope, err := h.resolveSocialConfig(context.Background(), tenantID, clientID, "google")
		return cfg, scope, err
	}

	t.Run("a sign-in that names no app uses the tenant's", func(t *testing.T) {
		calls := 0
		h := newHandler(func() (*socialLoginConfig, bool, error) {
			t.Fatal("the app level must not be asked")
			return nil, false, nil
		}, &calls)
		cfg, scope, err := resolve(t, h, "")
		if err != nil || cfg != tenantCfg || scope != socialScopeTenant || calls != 1 {
			t.Fatalf("got cfg %v scope %v err %v tenant lookups %d", cfg, scope, err, calls)
		}
	})
	t.Run("an app that owns none uses the tenant's", func(t *testing.T) {
		calls := 0
		h := newHandler(func() (*socialLoginConfig, bool, error) { return nil, false, nil }, &calls)
		cfg, scope, err := resolve(t, h, "gcid_app")
		if err != nil || cfg != tenantCfg || scope != socialScopeTenant || calls != 1 {
			t.Fatalf("got cfg %v scope %v err %v tenant lookups %d", cfg, scope, err, calls)
		}
	})
	t.Run("an app that owns one uses it, and the tenant is not asked", func(t *testing.T) {
		calls := 0
		h := newHandler(func() (*socialLoginConfig, bool, error) { return appCfg, true, nil }, &calls)
		cfg, scope, err := resolve(t, h, "gcid_app")
		if err != nil || cfg != appCfg || scope != socialScopeClient || calls != 0 {
			t.Fatalf("got cfg %v scope %v err %v tenant lookups %d", cfg, scope, err, calls)
		}
	})
	t.Run("an entry switched off is not configured, and nothing is fallen back to", func(t *testing.T) {
		calls := 0
		h := newHandler(func() (*socialLoginConfig, bool, error) { return nil, true, nil }, &calls)
		_, scope, err := resolve(t, h, "gcid_app")
		if !errors.Is(err, errSocialProviderNotConfigured) || !errors.Is(err, errSocialProviderOffForClient) || scope != socialScopeClient || calls != 0 {
			t.Fatalf("got scope %v err %v tenant lookups %d", scope, err, calls)
		}
	})
	t.Run("an entry that cannot be read is an error, not a fallback", func(t *testing.T) {
		calls := 0
		h := newHandler(func() (*socialLoginConfig, bool, error) { return nil, false, errors.New("database gone") }, &calls)
		_, _, err := resolve(t, h, "gcid_app")
		if err == nil || errors.Is(err, errSocialProviderNotConfigured) || calls != 0 {
			t.Fatalf("got err %v tenant lookups %d", err, calls)
		}
	})
}

func TestSocialLogin_TheAppsConnectorIsUsedAtStart(t *testing.T) {
	f := newSocialFlow(t)
	var gotCfg *socialLoginConfig
	f.h.socialConnectorFactory = func(_ string, cfg *socialLoginConfig) (social.Connector, error) {
		gotCfg = cfg
		return f.conn, nil
	}
	f.h.clientSocialConfigLoader = func(_ context.Context, _ uuid.UUID, clientID, provider string) (*socialLoginConfig, bool, error) {
		if clientID == testClientID && provider == "google" {
			return &socialLoginConfig{ClientID: "app-idp"}, true, nil
		}
		return nil, false, nil
	}

	// The app owns one for the provider: its credentials build the connector,
	// and the state remembers the level.
	w := f.serve(t, "/api/v1/auth/social/google?"+socialStartQuery().Encode())
	if w.Code != http.StatusFound || gotCfg == nil || gotCfg.ClientID != "app-idp" {
		t.Fatalf("the app's connector must be used: %d cfg %+v", w.Code, gotCfg)
	}
	st, ok := socialStates.Get(f.conn.gotState)
	if !ok || st.ConfigScope != socialScopeClient || st.oauthClientID() != testClientID {
		t.Fatalf("the state must remember the app's level: %+v", st)
	}

	// An app that owns none starts with the tenant's, as before.
	q := socialStartQuery()
	q.Set("client_id", "gcid_other")
	gotCfg = nil
	w = f.serve(t, "/api/v1/auth/social/google?"+q.Encode())
	if w.Code != http.StatusFound || gotCfg == nil || gotCfg.ClientID != "idp-client" {
		t.Fatalf("the tenant's connector must be used: %d cfg %+v", w.Code, gotCfg)
	}
	if st, ok := socialStates.Get(f.conn.gotState); !ok || st.ConfigScope != socialScopeTenant {
		t.Fatalf("the state must say the tenant's level: %+v", st)
	}
}

func TestSocialLogin_AnAppsEntrySwitchedOff(t *testing.T) {
	f := newSocialFlow(t)
	f.h.clientSocialConfigLoader = func(context.Context, uuid.UUID, string, string) (*socialLoginConfig, bool, error) {
		return nil, true, nil
	}
	w := f.serve(t, "/api/v1/auth/social/google?"+socialStartQuery().Encode())
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "switched off for this app") {
		t.Fatalf("the app must be answered 404, not signed in through the tenant's: %d %s", w.Code, w.Body.String())
	}
	// A sign-in that names no app never asks the app level.
	w = f.serve(t, "/api/v1/auth/social/google")
	if w.Code != http.StatusFound {
		t.Fatalf("the legacy flow must start as before: %d %s", w.Code, w.Body.String())
	}
}

func TestSocialCallback_ReloadsTheLevelTheStartRecorded(t *testing.T) {
	start := func(t *testing.T, f *socialFlow) string {
		t.Helper()
		w := f.serve(t, "/api/v1/auth/social/google?"+socialStartQuery().Encode())
		if w.Code != http.StatusFound {
			t.Fatalf("start: %d %s", w.Code, w.Body.String())
		}
		return f.conn.gotState
	}

	// Started on the app's connector, which is gone by the callback: "not
	// configured for this app", and never the tenant's credentials.
	f := newSocialFlow(t)
	gone := false
	tenantCalls := 0
	f.h.socialConfigLoader = func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) {
		tenantCalls++
		return &socialLoginConfig{ClientID: "idp-client"}, nil
	}
	f.h.clientSocialConfigLoader = func(context.Context, uuid.UUID, string, string) (*socialLoginConfig, bool, error) {
		if gone {
			return nil, false, nil
		}
		return &socialLoginConfig{ClientID: "app-idp"}, true, nil
	}
	state := start(t, f)
	gone = true
	w := f.serve(t, "/api/v1/auth/social/google/callback?code=c&state="+state)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "not configured for this app") {
		t.Fatalf("callback: %d %s", w.Code, w.Body.String())
	}
	if tenantCalls != 0 || f.conn.cbState != "" || f.ticketCalls != 0 {
		t.Fatalf("nothing may be exchanged or issued: tenant lookups %d, exchange %q, tickets %d", tenantCalls, f.conn.cbState, f.ticketCalls)
	}

	// Started on the tenant's connector: the callback stays on it, whatever
	// the app owns by then.
	f = newSocialFlow(t)
	owns := false
	var gotCfg *socialLoginConfig
	f.h.socialConnectorFactory = func(_ string, cfg *socialLoginConfig) (social.Connector, error) {
		gotCfg = cfg
		return f.conn, nil
	}
	f.h.clientSocialConfigLoader = func(context.Context, uuid.UUID, string, string) (*socialLoginConfig, bool, error) {
		if owns {
			return &socialLoginConfig{ClientID: "app-idp"}, true, nil
		}
		return nil, false, nil
	}
	state = start(t, f)
	owns = true
	gotCfg = nil
	w = f.serve(t, "/api/v1/auth/social/google/callback?code=c&state="+state)
	if w.Code != http.StatusFound || gotCfg == nil || gotCfg.ClientID != "idp-client" || f.ticketCalls != 1 {
		t.Fatalf("the callback must reload the tenant's connector: %d cfg %+v tickets %d", w.Code, gotCfg, f.ticketCalls)
	}
}

func TestSocialNative_TheAppsConnectorIsUsed(t *testing.T) {
	// The tenant's Apple connector does not register this app for native
	// sign-in; the app's own does. The answer follows the app's entry.
	f := newNativeHarness(map[string]string{"gcid_someone_else": "com.example.other"}, false, func(uuid.UUID) (uuid.UUID, error) {
		return uuid.New(), nil
	})
	f.h.clientSocialConfigLoader = func(_ context.Context, _ uuid.UUID, clientID, provider string) (*socialLoginConfig, bool, error) {
		if provider == "apple" {
			return &socialLoginConfig{ClientID: "com.example.web", NativeApps: map[string]string{clientID: nativeAppID}}, true, nil
		}
		return nil, false, nil
	}
	var gotCfg *socialLoginConfig
	f.h.socialConnectorFactory = func(_ string, cfg *socialLoginConfig) (social.Connector, error) {
		gotCfg = cfg
		return f.conn, nil
	}
	w := f.post(t, nil)
	if w.Code != http.StatusOK || gotCfg == nil || gotCfg.ClientID != "com.example.web" {
		t.Fatalf("the app's connector must be used: %d cfg %+v body %s", w.Code, gotCfg, w.Body.String())
	}
	// Without an entry of its own the app is refused by the tenant's.
	f.h.clientSocialConfigLoader = func(context.Context, uuid.UUID, string, string) (*socialLoginConfig, bool, error) {
		return nil, false, nil
	}
	w = f.post(t, nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "native_not_enabled") {
		t.Fatalf("the tenant's connector must refuse the app: %d %s", w.Code, w.Body.String())
	}
}

func TestSocialConnectors_ScopeIsInEveryAnswer(t *testing.T) {
	l := newListing(&fakeSocialConnector{})
	l.rows = []socialConnectorRow{
		{ID: "apple-app", Slug: "apple", Native: true, Scope: socialScopeClient},
		{ID: "google-row", Slug: "google", Scope: socialScopeTenant},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/social/connectors?client_id=gcid_app", nil)
	req.Header.Set("X-Tenant-ID", uuid.NewString())
	rr := httptest.NewRecorder()
	l.handler.listSocialConnectors(rr, req)
	var body struct {
		Connectors []struct {
			Provider string `json:"provider"`
			Scope    string `json:"scope"`
		} `json:"connectors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	scopes := map[string]string{}
	for _, c := range body.Connectors {
		scopes[c.Provider] = c.Scope
	}
	if len(scopes) != 3 || scopes["apple"] != "client" || scopes["google"] != "tenant" || scopes["fake"] != "static" {
		t.Fatalf("every connector must say where it comes from: %v", scopes)
	}
}

func TestAccountDeletion_AppleProofUsesTheAppsConnector(t *testing.T) {
	// The tenant's Apple connector does not register the app; the app's own
	// does, and it is the one the proof is exchanged with.
	f := newDeletionProofHarness(t, true)
	f.h.socialConfigLoader = func(context.Context, uuid.UUID, string) (*socialLoginConfig, error) {
		return &socialLoginConfig{ClientID: "dev.tenant.apple", NativeApps: map[string]string{"gcid_someone_else": "com.example.other"}}, nil
	}
	f.h.clientSocialConfigLoader = func(_ context.Context, _ uuid.UUID, clientID, provider string) (*socialLoginConfig, bool, error) {
		return &socialLoginConfig{ClientID: "com.example.web", NativeApps: map[string]string{clientID: nativeAppID}}, true, nil
	}
	var gotCfg *socialLoginConfig
	f.h.socialConnectorFactory = func(_ string, cfg *socialLoginConfig) (social.Connector, error) {
		gotCfg = cfg
		return f.conn, nil
	}
	w := f.delete(t, appleProofBody(), true)
	if w.Code != http.StatusOK || gotCfg == nil || gotCfg.ClientID != "com.example.web" {
		t.Fatalf("the app's connector must be used: %d cfg %+v body %s", w.Code, gotCfg, w.Body.String())
	}

	// The app's entry switched off: said so, for the app.
	f.h.clientSocialConfigLoader = func(context.Context, uuid.UUID, string, string) (*socialLoginConfig, bool, error) {
		return nil, true, nil
	}
	w = f.delete(t, appleProofBody(), true)
	answer := decodeDeletion(t, w)
	if w.Code != http.StatusForbidden || answer.ErrorCode != "native_not_enabled" || !strings.Contains(answer.Error.Message, "for this app") {
		t.Fatalf("switched off: %d %+v", w.Code, answer)
	}
}
