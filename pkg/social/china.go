package social

// Mainland-China social login connectors.
//
// These providers do not follow RFC 6749/OIDC exactly: WeChat wraps errors as
// {errcode, errmsg} with HTTP 200, QQ may answer JSONP, Douyin nests payloads
// under {data: {...}, message}, Feishu/DingTalk/Weibo each spell "client
// id" differently. Each connector below speaks its provider's dialect but
// exposes the same Connector interface as the standard ones, so the login
// callback path (/api/v1/auth/social/callback) is unchanged.
//
// Setup is the same two values everywhere (app id + app secret); the endpoints
// are fixed here and never entered by an administrator.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// chinaHTTPClient is shared by the mainland-China connectors. Their token and
// userinfo endpoints can be slow or unreachable from outside China; a
// conservative timeout keeps a stalled IdP from pinning a callback goroutine.
var chinaHTTPClient = &http.Client{Timeout: 15 * time.Second}

// chinaAPIError is the union of the error envelopes these providers return
// with HTTP 200: WeChat {errcode, errmsg}, QQ {ret, msg}, Douyin
// {message:"error", data:{error_code, description}}, Feishu {code, msg},
// DingTalk {code, message}, Weibo {error, error_code}.
type chinaAPIError struct {
	Errno     int    `json:"errcode"`
	ErrorCode int    `json:"error_code"`
	Ret       int    `json:"ret"`
	Code      any    `json:"code"`
	ErrorText string `json:"error"`
	Errmsg    string `json:"errmsg"`
	Msg       string `json:"msg"`
	Message   string `json:"message"`
}

// Error returns a provider-formatted reason, or "" when the payload carries no
// error marker.
func (e chinaAPIError) Error() string {
	var parts []string
	if e.ErrorText != "" {
		parts = append(parts, e.ErrorText)
	}
	if e.Errno != 0 {
		parts = append(parts, fmt.Sprintf("errcode %d", e.Errno))
	}
	if e.ErrorCode != 0 {
		parts = append(parts, fmt.Sprintf("error_code %d", e.ErrorCode))
	}
	if e.Ret != 0 {
		parts = append(parts, fmt.Sprintf("ret %d", e.Ret))
	}
	if c, ok := e.Code.(string); ok && c != "" && c != "0" && c != "success" {
		parts = append(parts, "code "+c)
	}
	if n, ok := e.Code.(float64); ok && n != 0 {
		parts = append(parts, fmt.Sprintf("code %d", int(n)))
	}
	if e.Errmsg != "" {
		parts = append(parts, e.Errmsg)
	}
	if e.Msg != "" {
		parts = append(parts, e.Msg)
	}
	if e.Message != "" && e.Message != "success" {
		parts = append(parts, e.Message)
	}
	return strings.Join(parts, ": ")
}

// hasError reports whether the payload carries any error marker.
func (e chinaAPIError) hasError() bool {
	return e.ErrorText != "" || e.Errno != 0 || e.ErrorCode != 0 || e.Ret != 0
}

// chinaGetJSON performs GET on endpoint with query and decodes the JSON body into dst.
func chinaGetJSON(ctx context.Context, endpoint string, query url.Values, headers map[string]string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", hostOf(endpoint), err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return chinaDoJSON(req, dst)
}

// chinaPostFormJSON POSTs a form body and decodes the JSON response into dst.
func chinaPostFormJSON(ctx context.Context, endpoint string, form url.Values, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", hostOf(endpoint), err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return chinaDoJSON(req, dst)
}

// chinaPostJSON POSTs a JSON body and decodes the JSON response into dst.
func chinaPostJSON(ctx context.Context, endpoint string, body any, headers map[string]string, dst any) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%s: encode request: %w", hostOf(endpoint), err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(buf)))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", hostOf(endpoint), err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return chinaDoJSON(req, dst)
}

func hostOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host
	}
	return "idp"
}

// chinaDoJSON executes req and decodes the JSON response into dst. Non-2xx
// responses are returned as an error whose message carries the status and a
// short provider error snippet; a 2xx body that is not JSON is an error
// without the body, because for token endpoints that body may be the token.
func chinaDoJSON(req *http.Request, dst any) error {
	host := hostOf(req.URL.String())
	resp, err := chinaHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", host, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d: %s", host, resp.StatusCode, truncateBody(raw))
	}
	raw = stripJSONP(raw)
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: unexpected response format", host)
	}
	return nil
}

// stripJSONP tolerates QQ Connect's `callback( {...} );` wrapper when a
// fmt=json hint is ignored.
func stripJSONP(raw []byte) []byte {
	s := strings.TrimSpace(string(raw))
	if strings.HasPrefix(s, "callback(") || strings.HasPrefix(s, "cb(") {
		if i := strings.IndexByte(s, '('); i >= 0 {
			if j := strings.LastIndexByte(s, ')'); j > i {
				return []byte(strings.TrimSpace(s[i+1 : j]))
			}
		}
	}
	return raw
}

func truncateBody(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	if s == "" {
		return "empty body"
	}
	return s
}

var errChinaMissingToken = errors.New("idp returned no access token")
