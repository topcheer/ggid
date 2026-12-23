package social

import (
	"context"
	"fmt"
	"net/url"
)

// wechatConnector implements "网站应用" WeChat login (open.weixin.qq.com,
// scope snsapi_login). Non-standard dialect: the token response carries the
// user's openid directly, errors come as {errcode, errmsg} with HTTP 200, and
// the user's email is never disclosed - so accounts are keyed on unionid
// (or openid when the app has no unionid) and created with a derived username.
type wechatConnector struct {
	appID       string
	appSecret   string
	authURL     string
	tokenURL    string
	userInfoURL string
}

// NewWeChatConnector creates a WeChat website-app connector.
func NewWeChatConnector(appID, appSecret string) Connector {
	return &wechatConnector{
		appID:       appID,
		appSecret:   appSecret,
		authURL:     "https://open.weixin.qq.com/connect/qrconnect",
		tokenURL:    "https://api.weixin.qq.com/sns/oauth2/access_token",
		userInfoURL: "https://api.weixin.qq.com/sns/userinfo",
	}
}

func (c *wechatConnector) ID() string          { return "wechat" }
func (c *wechatConnector) DisplayName() string { return "WeChat" }

func (c *wechatConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	q := url.Values{
		"appid":         {c.appID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {"snsapi_login"},
		"state":         {state},
	}
	return c.authURL + "?" + q.Encode() + "#wechat_redirect", nil
}

func (c *wechatConnector) HandleCallback(ctx context.Context, code, _, redirectURI string) (*UserInfo, error) {
	var tok struct {
		chinaAPIError
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		OpenID       string `json:"openid"`
		UnionID      string `json:"unionid"`
	}
	q := url.Values{
		"appid":      {c.appID},
		"secret":     {c.appSecret},
		"code":       {code},
		"grant_type": {"authorization_code"},
	}
	if err := chinaGetJSON(ctx, c.tokenURL, q, nil, &tok); err != nil {
		return nil, fmt.Errorf("wechat token exchange: %w", err)
	}
	if tok.hasError() {
		return nil, fmt.Errorf("wechat token exchange: %s", tok.Error())
	}
	if tok.AccessToken == "" || tok.OpenID == "" {
		return nil, fmt.Errorf("wechat token exchange: %w", errChinaMissingToken)
	}

	var u struct {
		chinaAPIError
		OpenID     string `json:"openid"`
		UnionID    string `json:"unionid"`
		Nickname   string `json:"nickname"`
		HeadImgURL string `json:"headimgurl"`
	}
	uq := url.Values{
		"access_token": {tok.AccessToken},
		"openid":       {tok.OpenID},
		"lang":         {"zh_CN"},
	}
	if err := chinaGetJSON(ctx, c.userInfoURL, uq, nil, &u); err != nil {
		return nil, fmt.Errorf("wechat userinfo: %w", err)
	}
	if u.hasError() {
		return nil, fmt.Errorf("wechat userinfo: %s", u.Error())
	}

	externalID := u.UnionID
	if externalID == "" {
		externalID = tok.UnionID
	}
	if externalID == "" {
		externalID = tok.OpenID
	}
	return &UserInfo{
		Provider:   c.ID(),
		ExternalID: externalID,
		Name:       u.Nickname,
		AvatarURL:  u.HeadImgURL,
		RawClaims: map[string]any{
			"openid":  coalesce(u.OpenID, tok.OpenID),
			"unionid": coalesce(u.UnionID, tok.UnionID),
		},
	}, nil
}

func coalesce(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
