package social

import (
	"context"
	"fmt"
	"net/url"
)

// qqConnector implements QQ Connect (connect.qq.com). Dialect notes: the
// token endpoint returns a plain access_token (no id_token), the user's openid
// comes from a separate /oauth2.0/me call, and profile data is fetched from
// user/get_user_info with ret=0 marking success. Email is not exposed; the
// account is keyed on openid.
type qqConnector struct {
	appID       string
	appKey      string
	authURL     string
	tokenURL    string
	meURL       string
	userInfoURL string
}

// NewQQConnector creates a QQ Connect connector (appID + appKey).
func NewQQConnector(appID, appKey string) Connector {
	return &qqConnector{
		appID:       appID,
		appKey:      appKey,
		authURL:     "https://graph.qq.com/oauth2.0/authorize",
		tokenURL:    "https://graph.qq.com/oauth2.0/token",
		meURL:       "https://graph.qq.com/oauth2.0/me",
		userInfoURL: "https://graph.qq.com/user/get_user_info",
	}
}

func (c *qqConnector) ID() string          { return "qq" }
func (c *qqConnector) DisplayName() string { return "QQ" }

func (c *qqConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	q := url.Values{
		"response_type": {"code"},
		"client_id":     {c.appID},
		"redirect_uri":  {redirectURI},
		"state":         {state},
		"scope":         {"get_user_info"},
	}
	return c.authURL + "?" + q.Encode(), nil
}

func (c *qqConnector) HandleCallback(ctx context.Context, code, _, redirectURI string) (*UserInfo, error) {
	var tok struct {
		chinaAPIError
		AccessToken string `json:"access_token"`
	}
	q := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {c.appID},
		"client_secret": {c.appKey},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"fmt":           {"json"},
	}
	if err := chinaGetJSON(ctx, c.tokenURL, q, nil, &tok); err != nil {
		return nil, fmt.Errorf("qq token exchange: %w", err)
	}
	if tok.hasError() {
		return nil, fmt.Errorf("qq token exchange: %s", tok.Error())
	}
	if tok.AccessToken == "" {
		return nil, fmt.Errorf("qq token exchange: %w", errChinaMissingToken)
	}

	var me struct {
		chinaAPIError
		ClientID string `json:"client_id"`
		OpenID   string `json:"openid"`
	}
	if err := chinaGetJSON(ctx, c.meURL, url.Values{"access_token": {tok.AccessToken}, "fmt": {"json"}}, nil, &me); err != nil {
		return nil, fmt.Errorf("qq openid: %w", err)
	}
	if me.hasError() {
		return nil, fmt.Errorf("qq openid: %s", me.Error())
	}
	if me.OpenID == "" {
		return nil, fmt.Errorf("qq openid: %w", errChinaMissingToken)
	}

	var u struct {
		chinaAPIError
		Nickname string `json:"nickname"`
		Avatar   string `json:"figureurl_qq_2"`
		Avatar1  string `json:"figureurl_qq_1"`
	}
	uq := url.Values{
		"access_token":       {tok.AccessToken},
		"oauth_consumer_key": {c.appID},
		"openid":             {me.OpenID},
	}
	if err := chinaGetJSON(ctx, c.userInfoURL, uq, nil, &u); err != nil {
		return nil, fmt.Errorf("qq userinfo: %w", err)
	}
	if u.hasError() {
		return nil, fmt.Errorf("qq userinfo: %s", u.Error())
	}

	return &UserInfo{
		Provider:   c.ID(),
		ExternalID: me.OpenID,
		Name:       u.Nickname,
		AvatarURL:  coalesce(u.Avatar, u.Avatar1),
		RawClaims: map[string]any{
			"openid": me.OpenID,
		},
	}, nil
}
