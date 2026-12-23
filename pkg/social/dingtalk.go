package social

import (
	"context"
	"fmt"
	"net/url"
)

// dingtalkConnector implements DingTalk (钉钉) user login via the OAuth 2.0
// "new" flow: login.dingtalk.com/oauth2/auth with scope openid, the
// userAccessToken endpoint (JSON-in/JSON-out, camelCase fields) and
// contact/users/me for the profile. Errors come as {code, message}.
type dingtalkConnector struct {
	clientID     string
	clientSecret string
	authURL      string
	tokenURL     string
	userInfoURL  string
}

// NewDingTalkConnector creates a DingTalk connector (client_id + client_secret,
// shown as AppKey / AppSecret in the DingTalk console).
func NewDingTalkConnector(clientID, clientSecret string) Connector {
	return &dingtalkConnector{
		clientID:     clientID,
		clientSecret: clientSecret,
		authURL:      "https://login.dingtalk.com/oauth2/auth",
		tokenURL:     "https://api.dingtalk.com/v1.0/oauth2/userAccessToken",
		userInfoURL:  "https://api.dingtalk.com/v1.0/contact/users/me",
	}
}

func (c *dingtalkConnector) ID() string          { return "dingtalk" }
func (c *dingtalkConnector) DisplayName() string { return "DingTalk" }

func (c *dingtalkConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	q := url.Values{
		"client_id":     {c.clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {"openid"},
		"state":         {state},
		"prompt":        {"consent"},
	}
	return c.authURL + "?" + q.Encode(), nil
}

func (c *dingtalkConnector) HandleCallback(ctx context.Context, code, _, redirectURI string) (*UserInfo, error) {
	var tok struct {
		chinaAPIError
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpireIn     int    `json:"expireIn"`
		CorpID       string `json:"corpId"`
	}
	body := map[string]string{
		"clientId":     c.clientID,
		"clientSecret": c.clientSecret,
		"code":         code,
		"grantType":    "authorization_code",
	}
	if err := chinaPostJSON(ctx, c.tokenURL, body, nil, &tok); err != nil {
		return nil, fmt.Errorf("dingtalk token exchange: %w", err)
	}
	if tok.hasError() {
		return nil, fmt.Errorf("dingtalk token exchange: %s", tok.Error())
	}
	if tok.AccessToken == "" {
		return nil, fmt.Errorf("dingtalk token exchange: %w", errChinaMissingToken)
	}

	var u struct {
		chinaAPIError
		Nick      string `json:"nick"`
		AvatarURL string `json:"avatarUrl"`
		Mobile    string `json:"mobile"`
		OpenID    string `json:"openId"`
		UnionID   string `json:"unionId"`
		Email     string `json:"email"`
	}
	if err := chinaGetJSON(ctx, c.userInfoURL, url.Values{}, map[string]string{"Authorization": "Bearer " + tok.AccessToken}, &u); err != nil {
		return nil, fmt.Errorf("dingtalk userinfo: %w", err)
	}
	if u.hasError() {
		return nil, fmt.Errorf("dingtalk userinfo: %s", u.Error())
	}
	externalID := coalesce(u.UnionID, u.OpenID)
	if externalID == "" {
		return nil, fmt.Errorf("dingtalk userinfo: %w", errChinaMissingToken)
	}

	return &UserInfo{
		Provider:   c.ID(),
		ExternalID: externalID,
		Name:       u.Nick,
		Email:      u.Email,
		AvatarURL:  u.AvatarURL,
		// DingTalk returns the address but does not attest verification.
		EmailVerified: false,
		RawClaims: map[string]any{
			"open_id":  u.OpenID,
			"union_id": u.UnionID,
			"corp_id":  tok.CorpID,
		},
	}, nil
}
