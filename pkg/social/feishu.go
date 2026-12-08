package social

import (
	"context"
	"fmt"
	"net/url"
)

// feishuConnector implements Feishu / Lark (open.feishu.cn) user login via the
// authen/v2 token endpoint and authen/v1/user_info. Dialect notes: the
// authorization request takes app_id and scope contact:user.base:readonly,
// the token endpoint is JSON-in/JSON-out with client_id/client_secret field
// names, and every response is wrapped as {code: 0, msg, ...}. The user's
// email (personal or enterprise) is returned when the app has the scope, but
// Feishu does not attest verification, so EmailVerified stays false.
type feishuConnector struct {
	appID       string
	appSecret   string
	authURL     string
	tokenURL    string
	userInfoURL string
}

// NewFeishuConnector creates a Feishu (Lark) connector (app_id + app_secret).
func NewFeishuConnector(appID, appSecret string) Connector {
	return &feishuConnector{
		appID:       appID,
		appSecret:   appSecret,
		authURL:     "https://open.feishu.cn/open-apis/authen/v1/authorize",
		tokenURL:    "https://open.feishu.cn/open-apis/authen/v2/oauth/token",
		userInfoURL: "https://open.feishu.cn/open-apis/authen/v1/user_info",
	}
}

func (c *feishuConnector) ID() string          { return "feishu" }
func (c *feishuConnector) DisplayName() string { return "Feishu" }

func (c *feishuConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	q := url.Values{
		"app_id":       {c.appID},
		"redirect_uri": {redirectURI},
		"state":        {state},
		"scope":        {"contact:user.base:readonly"},
	}
	return c.authURL + "?" + q.Encode(), nil
}

func (c *feishuConnector) HandleCallback(ctx context.Context, code, _, redirectURI string) (*UserInfo, error) {
	var tok struct {
		chinaAPIError
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	body := map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     c.appID,
		"client_secret": c.appSecret,
		"code":          code,
		"redirect_uri":  redirectURI,
	}
	if err := chinaPostJSON(ctx, c.tokenURL, body, nil, &tok); err != nil {
		return nil, fmt.Errorf("feishu token exchange: %w", err)
	}
	if tok.hasError() {
		return nil, fmt.Errorf("feishu token exchange: %s", tok.Error())
	}
	if tok.AccessToken == "" {
		return nil, fmt.Errorf("feishu token exchange: %w", errChinaMissingToken)
	}

	var u struct {
		chinaAPIError
		Data struct {
			Name             string `json:"name"`
			EnName           string `json:"en_name"`
			OpenID           string `json:"open_id"`
			UnionID          string `json:"union_id"`
			UserID           string `json:"user_id"`
			Email            string `json:"email"`
			EnterpriseEmail  string `json:"enterprise_email"`
			AvatarURL        string `json:"avatar_url"`
			EnterpriseUserID string `json:"enterprise_user_id"`
		} `json:"data"`
	}
	if err := chinaGetJSON(ctx, c.userInfoURL, url.Values{}, map[string]string{"Authorization": "Bearer " + tok.AccessToken}, &u); err != nil {
		return nil, fmt.Errorf("feishu userinfo: %w", err)
	}
	if u.hasError() {
		return nil, fmt.Errorf("feishu userinfo: %s", u.Error())
	}
	if u.Data.OpenID == "" {
		return nil, fmt.Errorf("feishu userinfo: %w", errChinaMissingToken)
	}

	email := coalesce(u.Data.Email, u.Data.EnterpriseEmail)
	return &UserInfo{
		Provider:   c.ID(),
		ExternalID: u.Data.OpenID,
		Name:       coalesce(u.Data.Name, u.Data.EnName),
		Email:      email,
		AvatarURL:  u.Data.AvatarURL,
		// Feishu reports the address but does not attest verification.
		EmailVerified: false,
		RawClaims: map[string]any{
			"open_id":            u.Data.OpenID,
			"union_id":           u.Data.UnionID,
			"user_id":            u.Data.UserID,
			"enterprise_user_id": u.Data.EnterpriseUserID,
			"enterprise_email":   u.Data.EnterpriseEmail,
		},
	}, nil
}
