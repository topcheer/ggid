package social

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
)

// weiboConnector implements Weibo (微博) website login via api.weibo.com
// OAuth2. Dialect notes: credentials are named client_id/client_secret but
// issued as App Key/App Secret, the token response carries a numeric uid (not
// a string), and token errors are returned with HTTP 200 as {error,
// error_code}. Profile data comes from users/show.json.
type weiboConnector struct {
	apiKey      string
	appSecret   string
	authURL     string
	tokenURL    string
	userInfoURL string
}

// NewWeiboConnector creates a Weibo connector (app_key + app_secret).
func NewWeiboConnector(appKey, appSecret string) Connector {
	return &weiboConnector{
		apiKey:      appKey,
		appSecret:   appSecret,
		authURL:     "https://api.weibo.com/oauth2/authorize",
		tokenURL:    "https://api.weibo.com/oauth2/access_token",
		userInfoURL: "https://api.weibo.com/2/users/show.json",
	}
}

func (c *weiboConnector) ID() string          { return "weibo" }
func (c *weiboConnector) DisplayName() string { return "Weibo" }

func (c *weiboConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	q := url.Values{
		"client_id":     {c.apiKey},
		"response_type": {"code"},
		"redirect_uri":  {redirectURI},
		"state":         {state},
	}
	return c.authURL + "?" + q.Encode(), nil
}

func (c *weiboConnector) HandleCallback(ctx context.Context, code, _, redirectURI string) (*UserInfo, error) {
	var tok struct {
		chinaAPIError
		AccessToken string      `json:"access_token"`
		UID         json.Number `json:"uid"`
	}
	form := url.Values{
		"client_id":     {c.apiKey},
		"client_secret": {c.appSecret},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {redirectURI},
		"code":          {code},
	}
	if err := chinaPostFormJSON(ctx, c.tokenURL, form, &tok); err != nil {
		return nil, fmt.Errorf("weibo token exchange: %w", err)
	}
	if tok.hasError() {
		return nil, fmt.Errorf("weibo token exchange: %s", tok.Error())
	}
	if tok.AccessToken == "" || tok.UID.String() == "" {
		return nil, fmt.Errorf("weibo token exchange: %w", errChinaMissingToken)
	}
	uid := tok.UID.String()

	var u struct {
		chinaAPIError
		ID              json.Number `json:"id"`
		IDStr           string      `json:"idstr"`
		ScreenName      string      `json:"screen_name"`
		Name            string      `json:"name"`
		ProfileImageURL string      `json:"profile_image_url"`
		AvatarLarge     string      `json:"avatar_large"`
		Email           string      `json:"email"`
	}
	uq := url.Values{"access_token": {tok.AccessToken}, "uid": {uid}}
	if err := chinaGetJSON(ctx, c.userInfoURL, uq, nil, &u); err != nil {
		return nil, fmt.Errorf("weibo userinfo: %w", err)
	}
	if u.hasError() {
		return nil, fmt.Errorf("weibo userinfo: %s", u.Error())
	}

	return &UserInfo{
		Provider:   c.ID(),
		ExternalID: uid,
		Name:       coalesce(u.ScreenName, u.Name),
		Email:      u.Email,
		AvatarURL:  coalesce(u.AvatarLarge, u.ProfileImageURL),
		RawClaims: map[string]any{
			"uid":   uid,
			"idstr": u.IDStr,
		},
	}, nil
}
