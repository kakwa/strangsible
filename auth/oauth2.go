package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

// ErrOAuthState is returned when the authorization state is unknown or
// expired.
var ErrOAuthState = errors.New("auth: invalid or expired oauth2 state")

// ErrOAuthIdentity is returned when the provider response does not carry a
// usable username.
var ErrOAuthIdentity = errors.New("auth: oauth2 response has no username")

// OAuth2Config configures OAuth2/OIDC-backed login (e.g. Keycloak).
type OAuth2Config struct {
	ClientID      string   `yaml:"client_id,omitempty"`
	ClientSecret  string   `yaml:"client_secret,omitempty"`
	AuthURL       string   `yaml:"auth_url,omitempty"`
	TokenURL      string   `yaml:"token_url,omitempty"`
	UserInfoURL   string   `yaml:"user_info_url,omitempty"`
	Scopes        []string `yaml:"scopes,omitempty"`
	RedirectURL   string   `yaml:"redirect_url,omitempty"`
	UsernameClaim string   `yaml:"username_claim,omitempty"`
	GroupsClaim   string   `yaml:"groups_claim,omitempty"`
	SkipTLSVerify bool     `yaml:"skip_tls_verify,omitempty"`
	CAFile        string   `yaml:"ca_file,omitempty"`
}

// OAuth2Client drives the OAuth2 authorization-code flow and maps provider
// userinfo claims to an Identity.
type OAuth2Client struct {
	cfg      OAuth2Config
	oauth    *oauth2.Config
	http     *http.Client
	stateTTL time.Duration

	mu     sync.Mutex
	states map[string]time.Time
}

// NewOAuth2Client returns a validated OAuth2Client from cfg.
func NewOAuth2Client(cfg OAuth2Config) (*OAuth2Client, error) {
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("auth: oauth2 client_id and client_secret are required")
	}
	if cfg.AuthURL == "" || cfg.TokenURL == "" || cfg.UserInfoURL == "" {
		return nil, errors.New("auth: oauth2 auth_url, token_url and user_info_url are required")
	}
	if cfg.RedirectURL == "" {
		return nil, errors.New("auth: oauth2 redirect_url is required")
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = "preferred_username"
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// A TLS config is built only when the operator asked for one — a trust
	// pool and/or skipping verification.
	tc, err := buildTLSConfig(cfg.CAFile, cfg.SkipTLSVerify, "oauth2")
	if err != nil {
		return nil, err
	}
	if tc != nil {
		transport.TLSClientConfig = tc
	}
	return &OAuth2Client{
		cfg: cfg,
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     oauth2.Endpoint{AuthURL: cfg.AuthURL, TokenURL: cfg.TokenURL},
			RedirectURL:  cfg.RedirectURL,
			Scopes:       cfg.Scopes,
		},
		http:     &http.Client{Transport: transport, Timeout: 30 * time.Second},
		stateTTL: 5 * time.Minute,
		states:   make(map[string]time.Time),
	}, nil
}

// Begin starts a new login and returns the state value to send to the
// provider and the authorization URL to redirect the browser to.
func (c *OAuth2Client) Begin() (state, url string) {
	state = randomState()
	c.mu.Lock()
	now := time.Now()
	for k, exp := range c.states {
		if now.After(exp) {
			delete(c.states, k)
		}
	}
	c.states[state] = now.Add(c.stateTTL)
	c.mu.Unlock()
	return state, c.oauth.AuthCodeURL(state)
}

// Complete exchanges code for userinfo and returns the identity. state must
// have been issued by Begin.
func (c *OAuth2Client) Complete(ctx context.Context, state, code string) (*Identity, error) {
	c.mu.Lock()
	exp, ok := c.states[state]
	delete(c.states, state)
	c.mu.Unlock()
	if !ok || time.Now().After(exp) {
		return nil, ErrOAuthState
	}
	token, err := c.oauth.Exchange(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("auth: oauth2 exchange: %w", err)
	}
	return c.identity(ctx, token.AccessToken)
}

func (c *OAuth2Client) identity(ctx context.Context, accessToken string) (*Identity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.UserInfoURL, nil)
	if err != nil {
		return nil, fmt.Errorf("auth: oauth2 userinfo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("auth: oauth2 userinfo: %w", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("auth: oauth2 userinfo body: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("auth: oauth2 userinfo: status %d", res.StatusCode)
	}
	var claims map[string]json.RawMessage
	if err := json.Unmarshal(body, &claims); err != nil {
		return nil, fmt.Errorf("auth: oauth2 userinfo parse: %w", err)
	}
	name, _ := claimString(claims, c.cfg.UsernameClaim)
	if name == "" {
		if v, ok := claims["sub"]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil {
				name = s
			}
		}
	}
	if name == "" {
		return nil, ErrOAuthIdentity
	}
	var groups []string
	if c.cfg.GroupsClaim != "" {
		if raw, ok := claims[c.cfg.GroupsClaim]; ok {
			var list []string
			if json.Unmarshal(raw, &list) == nil {
				groups = list
			} else {
				var s string
				if json.Unmarshal(raw, &s) == nil && s != "" {
					groups = strings.Split(s, ",")
				}
			}
		}
	}
	return &Identity{Name: name, Groups: groups}, nil
}

func claimString(claims map[string]json.RawMessage, name string) (string, bool) {
	raw, ok := claims[name]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func randomState() string {
	state, err := randomHex(32)
	if err != nil {
		panic(fmt.Sprintf("auth: crypto/rand: %v", err))
	}
	return state
}
