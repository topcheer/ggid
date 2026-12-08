package social

import (
	"context"
	"fmt"
	"net/url"
)

// douyinConnector implements Douyin (抖音) web login
// (developer.open-douyin.com, scope user_info). Dialect notes: credentials are
// named client_key / client_secret, both token and userinfo responses are
// wrapped as {data: {...}, message: "success"}, and the token response already
// contains the user's open_id. Email is not exposed.
type douyinConnector struct {
	clientKey    string
	clientSecret string
	authURL      string
	tokenURL     string
	userInfoURL  string
}

// NewDouyinConnector creates a Douyin connector (client_key + client_secret).
func NewDouyinConnector(clientKey, clientSecret string) Connector {
	return &douyinConnector{
		clientKey:    clientKey,
		clientSecret: clientSecret,
		authURL:      "https://open.douyin.com/platform/oauth/connect/",
		tokenURL:     "https://open.douyin.com/oauth/access_token/",
		userInfoURL:  "https://open.douyin.com/oauth/userinfo/",
	}
}

func (c *douyinConnector) ID() string          { return "douyin" }
func (c *douyinConnector) DisplayName() string { return "Douyin" }

func (c *douyinConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	q := url.Values{
		"client_key":    {c.clientKey},
		"response_type": {"code"},
		"scope":         {"user_info"},
		"redirect_uri":  {redirectURI},
		"state":         {state},
	}
	return c.authURL + "?" + q.Encode(), nil
}

// douyinEnvelope is the {message, data, extra} wrapper every Douyin OAuth
// endpoint returns. data carries error_code/description on failure.
type douyinEnvelope struct {
	Message string `json:"message"`
	Data    struct {
		chinaAPIError
		Description  string `json:"description"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		OpenID       string `json:"open_id"`
		Nickname     string `json:"nickname"`
		AvatarLarge  string `json:"avatar_larger"`
	} `json:"data"`
}

func (e douyinEnvelope) err() error {
	if e.Message == "success" && !e.Data.hasError() {
		return nil
	}
	reason := e.Message
	if e.Data.Error() != "" {
		reason += ": " + e.Data.Error()
	}
	if e.Data.Description != "" {
		reason += ": " + e.Data.Description
	}
	return fmt.Errorf("%s", reason)
}

func (c *douyinConnector) HandleCallback(ctx context.Context, code, _, redirectURI string) (*UserInfo, error) {
	form := url.Values{
		"client_key":    {c.clientKey},
		"client_secret": {c.clientSecret},
		"grant_type":    {"authorization_code"},
		"code":          {code},
	}
	var tok douyinEnvelope
	if err := chinaPostFormJSON(ctx, c.tokenURL, form, &tok); err != nil {
		return nil, fmt.Errorf("douyin token exchange: %w", err)
	}
	if err := tok.err(); err != nil {
		return nil, fmt.Errorf("douyin token exchange: %w", err)
	}
	if tok.Data.AccessToken == "" || tok.Data.OpenID == "" {
		return nil, fmt.Errorf("douyin token exchange: %w", errChinaMissingToken)
	}

	var u douyinEnvelope
	uq := url.Values{"open_id": {tok.Data.OpenID}, "access_token": {tok.Data.AccessToken}}
	// The legacy /oauth/userinfo/ endpoint takes the token in the query; the
	// Bearer header is sent as well for the newer gateway behaviour.
	if err := chinaGetJSON(ctx, c.userInfoURL, uq, map[string]string{"Authorization": "Bearer " + tok.Data.AccessToken}, &u); err != nil {
		return nil, fmt.Errorf("douyin userinfo: %w", err)
	}
	if err := u.err(); err != nil {
		return nil, fmt.Errorf("douyin userinfo: %w", err)
	}

	openID := coalesce(u.Data.OpenID, tok.Data.OpenID)
	return &UserInfo{
		Provider:   c.ID(),
		ExternalID: openID,
		Name:       u.Data.Nickname,
		AvatarURL:  u.Data.AvatarLarge,
		RawClaims: map[string]any{
			"open_id": openID,
		},
	}, nil
}
