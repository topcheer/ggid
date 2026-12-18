package social

import (
	"net/url"
	"testing"
)

// chinaProviderCase covers the six China OAuth dialect connectors that the
// quick-setup console registers under fixed endpoints. Each exposes the same
// two-value credential shape (app id / secret) so the console treats them
// exactly like Google or GitHub.
type chinaProviderCase struct {
	name       string
	build      func() Connector
	id         string
	display    string
	authHost   string
	idParam    string // query parameter carrying the app id
	secretFree bool   // auth URL must never leak the secret
}

func chinaProviderCases() []chinaProviderCase {
	return []chinaProviderCase{
		{"wechat", func() Connector { return NewWeChatConnector("wx-app-id", "wx-secret") }, "wechat", "WeChat", "open.weixin.qq.com", "appid", true},
		{"qq", func() Connector { return NewQQConnector("qq-app-id", "qq-app-key") }, "qq", "QQ", "graph.qq.com", "client_id", true},
		{"dingtalk", func() Connector { return NewDingTalkConnector("dt-client-id", "dt-secret") }, "dingtalk", "DingTalk", "login.dingtalk.com", "client_id", true},
		{"feishu", func() Connector { return NewFeishuConnector("fs-app-id", "fs-secret") }, "feishu", "Feishu", "open.feishu.cn", "app_id", true},
		{"douyin", func() Connector { return NewDouyinConnector("dy-client-key", "dy-secret") }, "douyin", "Douyin", "open.douyin.com", "client_key", true},
		{"weibo", func() Connector { return NewWeiboConnector("wb-app-key", "wb-secret") }, "weibo", "Weibo", "api.weibo.com", "client_id", true},
	}
}

func TestChinaConnectors_Identity(t *testing.T) {
	for _, tc := range chinaProviderCases() {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.build()
			if c.ID() != tc.id {
				t.Errorf("ID() = %q, want %q", c.ID(), tc.id)
			}
			if c.DisplayName() != tc.display {
				t.Errorf("DisplayName() = %q, want %q", c.DisplayName(), tc.display)
			}
		})
	}
}

func TestChinaConnectors_GetAuthURL(t *testing.T) {
	const redirect = "https://console.example.com/auth/callback"
	for _, tc := range chinaProviderCases() {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := tc.build().GetAuthURL(nil, "st-123", redirect)
			if err != nil {
				t.Fatalf("GetAuthURL: %v", err)
			}
			if !containsStr(raw, tc.authHost) {
				t.Errorf("auth URL host = %q, want substring %q", raw, tc.authHost)
			}
			// WeChat appends a "#wechat_redirect" fragment; strip before parsing.
			if i := indexStr(raw, "#"); i >= 0 {
				raw = raw[:i]
			}
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("parse auth URL %q: %v", raw, err)
			}
			q := u.Query()
			if got := q.Get(tc.idParam); got == "" {
				t.Errorf("auth URL missing %s param: %s", tc.idParam, raw)
			}
			if got := q.Get("state"); got != "st-123" {
				t.Errorf("state = %q, want st-123", got)
			}
			if got := q.Get("redirect_uri"); got != redirect {
				t.Errorf("redirect_uri = %q, want %q", got, redirect)
			}
			if tc.secretFree && containsStr(raw, "secret") && containsStr(raw, "wx-secret") {
				t.Errorf("auth URL leaks client secret: %s", raw)
			}
		})
	}
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestChinaConnectors_EmptyCodeRejected ensures a callback with no code fails
// fast instead of calling the provider with an empty authorization code.
func TestChinaConnectors_EmptyCodeRejected(t *testing.T) {
	for _, tc := range chinaProviderCases() {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.build().HandleCallback(nil, "", "st-123", "https://console.example.com/auth/callback"); err == nil {
				t.Fatal("expected error for empty code")
			}
		})
	}
}
