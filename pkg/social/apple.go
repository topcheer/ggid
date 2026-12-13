package social

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"
)

// Apple's endpoints. Both token paths answer today (2026-12-10); the classic
// one is kept because it is what this connector has always called.
const (
	appleAuthURL  = "https://appleid.apple.com/auth/authorize"
	appleTokenURL = "https://appleid.apple.com/auth/token"
	appleIssuer   = "https://appleid.apple.com"
)

// appleJWKSURL is where Apple publishes the keys its ID tokens are signed
// with. A package variable so tests can point the connector at a local server.
var appleJWKSURL = "https://appleid.apple.com/auth/keys"

// appleClientSecretLifetime is how long a client secret generated from the
// .p8 key stays valid. Apple allows up to six months; a short-lived secret
// minted per exchange removes the rotation chore entirely.
const appleClientSecretLifetime = 10 * time.Minute

// AppleConfig configures the Sign in with Apple connector.
//
// The client secret Apple expects is a JWT signed by the developer. Supply it
// one of two ways:
//   - PrivateKey + TeamID + KeyID: the connector signs a fresh secret for every
//     exchange from the .p8 key (PKCS#8 PEM). Nothing expires on a schedule.
//   - ClientSecret: a pre-signed JWT. Apple caps it at six months, so it has to
//     be regenerated and replaced before then.
type AppleConfig struct {
	ClientID     string // Services ID (web flow) or App ID; the OAuth client_id and the ID token audience
	ClientSecret string // optional pre-signed client-secret JWT
	TeamID       string // required with PrivateKey
	KeyID        string // required with PrivateKey (the 10-character key identifier)
	PrivateKey   string // optional: the .p8 contents, PKCS#8 PEM
}

// appleConnector implements Apple Sign-In using the OAuth2 flow.
type appleConnector struct {
	config       *oauth2.Config
	clientSecret string            // pre-signed client secret, when no key is configured
	key          *ecdsa.PrivateKey // when the .p8 key is configured
	teamID       string
	keyID        string
	now          func() time.Time
}

// NewAppleConnector creates a Sign in with Apple connector from a pre-signed
// client secret.
func NewAppleConnector(clientID, clientSecret string) Connector {
	return &appleConnector{
		config: &oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Scopes:       []string{"name", "email"},
			Endpoint: oauth2.Endpoint{
				AuthURL:  appleAuthURL,
				TokenURL: appleTokenURL,
			},
		},
		clientSecret: clientSecret,
		now:          time.Now,
	}
}

// NewAppleConnectorWithKey creates a Sign in with Apple connector that signs
// its own client secrets with the team's .p8 key.
func NewAppleConnectorWithKey(clientID, teamID, keyID, privateKeyPEM string) (Connector, error) {
	if clientID == "" {
		return nil, errors.New("apple: client_id is required")
	}
	if teamID == "" || keyID == "" || privateKeyPEM == "" {
		return nil, errors.New("apple: team_id, key_id and private_key are all required")
	}
	block, _ := pem.Decode([]byte(privateKeyPEM))
	if block == nil {
		return nil, errors.New("apple: private_key is not a PEM key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("apple: private_key is not a PKCS#8 key (.p8): %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("apple: private_key must be a P-256 (ES256) key")
	}
	c := NewAppleConnector(clientID, "").(*appleConnector)
	c.key, c.teamID, c.keyID = key, teamID, keyID
	return c, nil
}

// FormCallbackConnector is implemented by providers that return the
// authorization result as an application/x-www-form-urlencoded POST
// (response_mode=form_post) instead of a redirect with query parameters.
// Apple is such a provider; it also sends the user's name and email in the
// same form, and only on the first authorization.
type FormCallbackConnector interface {
	// HandleFormCallback exchanges the code carried by the posted form.
	HandleFormCallback(ctx context.Context, form url.Values, redirectURI string) (*UserInfo, error)
}

// NativeCodeConnector is implemented by providers whose authorization code
// can come from the platform's own sign-in sheet instead of a browser
// redirect. Apple is such a provider: on iOS and macOS the app asks
// ASAuthorizationController, which returns a code issued for the app's App
// ID. Nothing is redirected, so the return URL the web flow needs is not
// involved.
type NativeCodeConnector interface {
	// HandleNativeCode exchanges a code the platform's sign-in API handed
	// to the app. appID is the provider's client the code was issued for
	// (Apple: the app's Bundle ID). userJSON is what the app sends about the
	// first authorization, {"first_name": "Ada", "last_name": "Lovelace"}:
	// its name is used, nothing else. The app sent it, so it proves nothing;
	// an address comes from the ID token.
	HandleNativeCode(ctx context.Context, code, appID, userJSON string) (*UserInfo, error)
}

// ErrCodeRejected is returned when the provider refused an authorization
// code: it expired, was used already, or was not issued for this client.
// Signing in again is the remedy; nothing is wrong at this end.
var ErrCodeRejected = errors.New("social: the provider rejected the authorization code")

var (
	_ Connector             = (*appleConnector)(nil)
	_ FormCallbackConnector = (*appleConnector)(nil)
	_ NativeCodeConnector   = (*appleConnector)(nil)
)

// ParseAppleUser parses the user JSON returned by Apple during the first login.
// Apple sends: {"name":{"firstName":"John","lastName":"Doe"},"email":"john@example.com"}
// This is only sent on the FIRST authorization; subsequent logins only have the ID token.
func ParseAppleUser(userJSON string) (name, email string) {
	if userJSON == "" {
		return "", ""
	}
	var data struct {
		Name struct {
			FirstName string `json:"firstName"`
			LastName  string `json:"lastName"`
		} `json:"name"`
		Email string `json:"email"`
	}
	if err := json.Unmarshal([]byte(userJSON), &data); err != nil {
		return "", ""
	}
	name = strings.TrimSpace(data.Name.FirstName + " " + data.Name.LastName)
	return name, data.Email
}

func (c *appleConnector) ID() string          { return "apple" }
func (c *appleConnector) DisplayName() string { return "Apple" }

func (c *appleConnector) GetAuthURL(_ context.Context, state, redirectURI string) (string, error) {
	c.config.RedirectURL = redirectURI
	// Apple requires response_mode=form_post for name/email scopes, so the
	// result arrives as a POST to the redirect URI (HandleFormCallback).
	return c.config.AuthCodeURL(state, oauth2.SetAuthURLParam("response_mode", "form_post")), nil
}

// clientSecretNow returns the client secret for one exchange as the
// connector's own client.
func (c *appleConnector) clientSecretNow() (string, error) {
	return c.clientSecretFor(c.config.ClientID)
}

// clientSecretFor returns the client secret for one exchange as subject: a
// freshly signed JWT when the .p8 key is configured, the pre-signed value
// otherwise. Apple binds a client secret to one client, so the subject is
// the client of the exchange - the Services ID for the web flow, the App ID
// for a native one. A pre-signed secret was made for one client and is
// refused for any other.
func (c *appleConnector) clientSecretFor(subject string) (string, error) {
	if c.key == nil {
		if c.clientSecret == "" {
			return "", errors.New("apple: no client secret configured")
		}
		if subject != c.config.ClientID {
			return "", errors.New("apple: a pre-signed client secret is bound to " + c.config.ClientID + " and cannot be used for " + subject)
		}
		return c.clientSecret, nil
	}
	now := c.now().UTC()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": c.teamID,
		"iat": now.Add(-30 * time.Second).Unix(), // tolerate clock skew
		"exp": now.Add(appleClientSecretLifetime).Unix(),
		"aud": appleIssuer,
		"sub": subject,
	})
	token.Header["kid"] = c.keyID
	signed, err := token.SignedString(c.key)
	if err != nil {
		return "", fmt.Errorf("apple: sign client secret: %w", err)
	}
	return signed, nil
}

// HandleCallback handles a redirect callback (code and state in the query).
func (c *appleConnector) HandleCallback(ctx context.Context, code, state, redirectURI string) (*UserInfo, error) {
	return c.exchange(ctx, code, "", redirectURI)
}

// HandleFormCallback handles a response_mode=form_post callback: the form
// carries the code, the state and - on the first authorization only - the
// user's name and email.
func (c *appleConnector) HandleFormCallback(ctx context.Context, form url.Values, redirectURI string) (*UserInfo, error) {
	if form == nil {
		return nil, errors.New("apple: empty callback form")
	}
	return c.exchange(ctx, form.Get("code"), form.Get("user"), redirectURI)
}

func (c *appleConnector) exchange(ctx context.Context, code, userJSON, redirectURI string) (*UserInfo, error) {
	if code == "" {
		return nil, errors.New("apple: missing authorization code")
	}
	// Name and email travel in the form on the first authorization only.
	formName, formEmail := ParseAppleUser(userJSON)
	return c.exchangeCode(ctx, appleExchange{
		code: code, clientID: c.config.ClientID, redirectURI: redirectURI,
		name: formName, formEmail: formEmail,
	})
}

// HandleNativeCode exchanges the code of the platform's sign-in sheet. No
// redirect URI is sent: the code was not issued for a web redirect, so the
// token endpoint is not given one.
func (c *appleConnector) HandleNativeCode(ctx context.Context, code, appID, userJSON string) (*UserInfo, error) {
	info, _, err := c.HandleNativeCodeWithTokens(ctx, code, appID, userJSON)
	return info, err
}

// HandleNativeCodeWithTokens is HandleNativeCode, and the tokens of the
// exchange as well: a sign-in throws them away, the proof of an account
// deletion keeps the refresh token to take the authorization back.
func (c *appleConnector) HandleNativeCodeWithTokens(ctx context.Context, code, appID, userJSON string) (*UserInfo, *Tokens, error) {
	if code == "" {
		return nil, nil, errors.New("apple: missing authorization code")
	}
	if appID == "" {
		return nil, nil, errors.New("apple: app id is required")
	}
	// The app sent the user object, so only its name is taken. The address
	// is what Apple puts in the ID token, and nothing else.
	return c.exchangeCodeWithTokens(ctx, appleExchange{code: code, clientID: appID, name: parseAppleNativeUser(userJSON)})
}

// RevokeRefreshToken asks Apple to take back the authorization a refresh
// token stands for, for the client the token was issued to.
//
// A token Apple no longer knows is not an error: nothing behind it is left
// to revoke. Any other refusal is ErrRevokeRejected, which a retry cannot
// change. Apple not answering, or answering with a 5xx, is an error worth
// another try. Neither the token nor the client secret is ever in an error.
func (c *appleConnector) RevokeRefreshToken(ctx context.Context, refreshToken, clientID string) error {
	if refreshToken == "" {
		return errors.New("apple: no refresh token to revoke")
	}
	if clientID == "" {
		clientID = c.config.ClientID
	}
	secret, err := c.clientSecretFor(clientID)
	if err != nil {
		return err
	}
	form := url.Values{
		"client_id":       {clientID},
		"client_secret":   {secret},
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		appleRevokeURL(c.config.Endpoint.TokenURL), strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("apple revoke: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := contextHTTPClient(ctx).Do(req)
	if err != nil {
		return fmt.Errorf("apple revoke: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		code := appleErrorCode(body, resp.StatusCode)
		if code == "invalid_grant" {
			return nil
		}
		return fmt.Errorf("%w (%s)", ErrRevokeRejected, code)
	default:
		return fmt.Errorf("apple revoke: Apple answered HTTP %d", resp.StatusCode)
	}
}

// appleRevokeURL is where an authorization is taken back: the host of the
// token endpoint, at its revoke path. It follows the token endpoint wherever
// that points - Apple's, and a test's.
func appleRevokeURL(tokenURL string) string {
	return strings.TrimSuffix(tokenURL, "/token") + "/revoke"
}

// contextHTTPClient is the HTTP client of the context - the one the oauth2
// library uses for the token exchange - or Go's default client.
func contextHTTPClient(ctx context.Context) *http.Client {
	if c, ok := ctx.Value(oauth2.HTTPClient).(*http.Client); ok && c != nil {
		return c
	}
	return http.DefaultClient
}

// appleErrorCode reads the error code of an error answer. Only what looks
// like one of Apple's codes is returned (lower-case letters and
// underscores): the rest of the body is never repeated into an error, where
// it would be logged.
func appleErrorCode(body []byte, status int) string {
	var refused struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &refused)
	if refused.Error == "" || len(refused.Error) > 40 {
		return fmt.Sprintf("HTTP %d", status)
	}
	for _, r := range refused.Error {
		if !(r >= 'a' && r <= 'z' || r == '_') {
			return fmt.Sprintf("HTTP %d", status)
		}
	}
	return refused.Error
}

// parseAppleNativeUser reads the name an app sends with a native sign-in:
// {"first_name": "Ada", "last_name": "Lovelace"} (the SDK's signInWithApple). It is
// not the shape of Apple's form_post `user` object: nothing was posted, the
// app composed it from what the sheet returned. Nothing else in it is read -
// an address is whatever Apple puts in the ID token.
func parseAppleNativeUser(userJSON string) string {
	if userJSON == "" {
		return ""
	}
	var data struct {
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
	}
	if err := json.Unmarshal([]byte(userJSON), &data); err != nil {
		return ""
	}
	return strings.TrimSpace(data.FirstName + " " + data.LastName)
}

// appleExchange is one token exchange with Apple.
type appleExchange struct {
	code        string
	clientID    string // what the code was issued for: the Services ID, or an App ID for a native sign-in
	redirectURI string // the web flow's return URL; empty for a native sign-in
	name        string // the display name of the first authorization
	formEmail   string // the address Apple's form carried; used only when the ID token has none
}

// exchangeCode is the token exchange that answers with the identity alone.
func (c *appleConnector) exchangeCode(ctx context.Context, x appleExchange) (*UserInfo, error) {
	info, _, err := c.exchangeCodeWithTokens(ctx, x)
	return info, err
}

// exchangeCodeWithTokens is the token exchange for one Apple client, and the
// refresh token Apple issued with it. The ID token has to be addressed to the
// client the code was issued for.
func (c *appleConnector) exchangeCodeWithTokens(ctx context.Context, x appleExchange) (*UserInfo, *Tokens, error) {
	secret, err := c.clientSecretFor(x.clientID)
	if err != nil {
		return nil, nil, err
	}
	cfg := *c.config
	cfg.ClientID = x.clientID
	cfg.ClientSecret = secret
	cfg.RedirectURL = x.redirectURI
	// Apple documents client_id and client_secret as form fields. The
	// library would otherwise try HTTP Basic first and only retry with the
	// form on failure.
	cfg.Endpoint.AuthStyle = oauth2.AuthStyleInParams

	token, err := cfg.Exchange(ctx, x.code)
	if err != nil {
		var rejected *oauth2.RetrieveError
		if errors.As(err, &rejected) && rejected.ErrorCode == "invalid_grant" {
			return nil, nil, fmt.Errorf("apple token exchange: %w (%s)", ErrCodeRejected, rejected.ErrorCode)
		}
		return nil, nil, fmt.Errorf("apple token exchange: %w", err)
	}

	// Apple returns the user identity in the ID token. It is verified here:
	// the response comes from Apple's token endpoint, but the token is still
	// checked on its own (signature, issuer, audience, expiry) so that a token
	// minted for another client, or by anyone but Apple, is never trusted.
	idToken, ok := token.Extra("id_token").(string)
	if !ok || idToken == "" {
		return nil, nil, fmt.Errorf("apple: no id_token in response")
	}
	profile, err := verifyAppleIDToken(ctx, idToken, x.clientID)
	if err != nil {
		return nil, nil, fmt.Errorf("apple: verify id_token: %w", err)
	}

	email := profile.Email
	if email == "" {
		email = x.formEmail
	}

	var issued *Tokens
	if token.RefreshToken != "" {
		issued = &Tokens{RefreshToken: token.RefreshToken}
	}
	return &UserInfo{
		Provider:      "apple",
		ExternalID:    profile.Sub,
		Email:         email,
		Name:          x.name,
		EmailVerified: bool(profile.EmailVerified),
		RawClaims:     profile.raw,
	}, issued, nil
}

// appleProfile represents claims in an Apple ID token JWT.
type appleProfile struct {
	Sub            string    `json:"sub"`
	Email          string    `json:"email"`
	EmailVerified  appleFlag `json:"email_verified"`
	IsPrivateEmail appleFlag `json:"is_private_email"`
	raw            map[string]any
}

// appleFlag is a claim Apple documents as "string or bool": email_verified
// and is_private_email. Apple's ID tokens carry booleans. "true" and "false"
// are the documented alternative, and what older tokens and this package's
// fixtures carried, which is how the string-only reading went unnoticed until
// the first real sign-in failed in the parser. Both shapes are read here.
//
// A claim that is absent or null is false, and so is a value of any other
// shape: nobody vouched for the address, so it is not a verified one.
type appleFlag bool

func (f *appleFlag) UnmarshalJSON(b []byte) error {
	*f = appleFlag(strings.EqualFold(strings.Trim(strings.TrimSpace(string(b)), `"`), "true"))
	return nil
}

// decodeAppleIDToken extracts the claims of an Apple ID token WITHOUT checking
// its signature. It is not a security check; use verifyAppleIDToken for any
// token that decides who a user is.
func decodeAppleIDToken(idToken string) (*appleProfile, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid JWT format")
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}

	var profile appleProfile
	if err := json.Unmarshal(payload, &profile); err != nil {
		return nil, fmt.Errorf("parse profile: %w", err)
	}

	return &profile, nil
}

// verifyAppleIDToken verifies an Apple ID token the way Apple requires of
// servers: RS256 signature against Apple's published keys, the expected
// issuer, this client as audience, and an unexpired `exp`.
func verifyAppleIDToken(ctx context.Context, idToken, audience string) (*appleProfile, error) {
	if audience == "" {
		return nil, errors.New("audience is required")
	}
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(appleIssuer),
		jwt.WithAudience(audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(60*time.Second),
	)
	var keyErr error
	token, err := parser.Parse(idToken, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("token has no kid")
		}
		key, err := appleSigningKey(ctx, kid)
		keyErr = err
		return key, err
	})
	if err != nil {
		if keyErr != nil {
			return nil, fmt.Errorf("fetch signing key: %w", keyErr)
		}
		return nil, err
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return nil, errors.New("invalid id_token claims")
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return nil, err
	}
	var profile appleProfile
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil, fmt.Errorf("parse profile: %w", err)
	}
	if profile.Sub == "" {
		return nil, errors.New("id_token has no sub")
	}
	profile.raw = map[string]any(claims)
	return &profile, nil
}

// appleKeyCache holds Apple's JWKS for a while so that every login does not
// fetch it, while a rotated key is still picked up.
type appleKeyCache struct {
	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

var appleKeys appleKeyCache

const appleKeysTTL = time.Hour

func appleSigningKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	appleKeys.mu.Lock()
	defer appleKeys.mu.Unlock()

	now := time.Now()
	fresh := now.Sub(appleKeys.fetched) < appleKeysTTL
	if !fresh || appleKeys.keys == nil || appleKeys.keys[kid] == nil {
		// Unknown kid on a fresh cache: refetch once, Apple may have rotated.
		if keys, err := fetchAppleKeys(ctx); err == nil {
			appleKeys.keys, appleKeys.fetched = keys, now
		} else if !fresh {
			return nil, err
		}
	}
	if key := appleKeys.keys[kid]; key != nil {
		return key, nil
	}
	return nil, fmt.Errorf("no Apple signing key with kid %q", kid)
}

func fetchAppleKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, appleJWKSURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Apple keys endpoint answered %d", resp.StatusCode)
	}
	var doc struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, err
	}
	keys := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || k.Kid == "" {
			continue
		}
		n, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			continue
		}
		e, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			continue
		}
		exp := new(big.Int).SetBytes(e)
		if !exp.IsInt64() {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exp.Int64())}
	}
	if len(keys) == 0 {
		return nil, errors.New("Apple published no RSA keys")
	}
	return keys, nil
}
