package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// OAuthConfig configures OAuth, the statefs Slack app's side of Add to
// Slack (docs/SPEC-0003-add-to-slack.md).
type OAuthConfig struct {
	// ClientID is the app's client id (public). ClientSecret and
	// SigningSecret never leave this adapter: not in an address, an error
	// or a log line.
	ClientID, ClientSecret, SigningSecret string
	// RedirectURI is the address of the callback, as the app's settings
	// list it (https://slack-gw.statefs.io/slack/oauth/callback).
	RedirectURI string
	// Scopes are the bot scopes the Allow page asks for.
	Scopes []string
	// APIURL is the base of the Web API (https://slack.com/api).
	APIURL string
	// AuthorizeURL is Slack's Allow page; empty means
	// https://slack.com/oauth/v2/authorize (the end to end test points it
	// at the fake Slack).
	AuthorizeURL string
	// HTTP is the transport; nil uses a client with a 30 second timeout.
	HTTP *http.Client
}

// OAuth implements core.SlackOAuth.
type OAuth struct {
	cfg OAuthConfig
	hc  *http.Client
}

// NewOAuth builds OAuth.
func NewOAuth(cfg OAuthConfig) *OAuth {
	cfg.APIURL = strings.TrimRight(cfg.APIURL, "/")
	if cfg.AuthorizeURL == "" {
		cfg.AuthorizeURL = "https://slack.com/oauth/v2/authorize"
	}
	hc := cfg.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &OAuth{cfg: cfg, hc: hc}
}

// AuthorizeURL implements core.SlackOAuth.
func (o *OAuth) AuthorizeURL(state string) string {
	q := url.Values{
		"client_id": {o.cfg.ClientID}, "scope": {strings.Join(o.cfg.Scopes, ",")},
		"redirect_uri": {o.cfg.RedirectURI}, "state": {state},
	}
	sep := "?"
	if strings.Contains(o.cfg.AuthorizeURL, "?") {
		sep = "&"
	}
	return o.cfg.AuthorizeURL + sep + q.Encode()
}

// Exchange implements core.SlackOAuth: oauth.v2.access with the app's
// credentials as HTTP Basic, so no secret is in a URL or a form.
func (o *OAuth) Exchange(ctx context.Context, code string) (core.OAuthGrant, error) {
	form := url.Values{"code": {code}, "redirect_uri": {o.cfg.RedirectURI}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.cfg.APIURL+"/oauth.v2.access", strings.NewReader(form.Encode()))
	if err != nil {
		return core.OAuthGrant{}, fmt.Errorf("slack oauth.v2.access: %w", err)
	}
	req.SetBasicAuth(o.cfg.ClientID, o.cfg.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := o.hc.Do(req)
	if err != nil {
		return core.OAuthGrant{}, fmt.Errorf("slack oauth.v2.access: %w", scrub(scrub(err, o.cfg.ClientSecret), code))
	}
	defer resp.Body.Close()
	var out struct {
		response
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
		BotUserID    string `json:"bot_user_id"`
		IsEnterprise bool   `json:"is_enterprise_install"`
		Team         struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"team"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return core.OAuthGrant{}, fmt.Errorf("slack oauth.v2.access: HTTP %d, not JSON", resp.StatusCode)
	}
	switch {
	case !out.OK:
		return core.OAuthGrant{}, fmt.Errorf("%w: slack oauth.v2.access: %s", core.ErrOAuthRefused, out.Error)
	case out.IsEnterprise && strings.HasPrefix(out.AccessToken, "xoxb-"):
		// The core refuses it, and gives the token back.
		return core.OAuthGrant{Enterprise: true, BotToken: out.AccessToken, TeamID: out.Team.ID}, nil
	case out.IsEnterprise:
		return core.OAuthGrant{}, errors.New("slack oauth.v2.access: an Enterprise Grid install of all workspaces is not supported")
	case out.TokenType != "bot" || !strings.HasPrefix(out.AccessToken, "xoxb-") || out.Team.ID == "" || out.BotUserID == "":
		return core.OAuthGrant{}, errors.New("slack oauth.v2.access: the answer holds no bot token, team or bot user")
	}
	g := core.OAuthGrant{TeamID: out.Team.ID, TeamName: out.Team.Name, BotUserID: out.BotUserID, BotToken: out.AccessToken}
	if out.Scope != "" {
		g.Scopes = strings.Split(out.Scope, ",")
	}
	return g, nil
}

// Revoke implements core.SlackOAuth: auth.revoke with the token as the
// bearer. A token that Slack no longer takes (token_revoked, invalid_auth
// and the like) is gone already, and that is not an error.
func (o *OAuth) Revoke(ctx context.Context, botToken string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.cfg.APIURL+"/auth.revoke", strings.NewReader(""))
	if err != nil {
		return fmt.Errorf("slack auth.revoke: %w", scrub(err, botToken))
	}
	req.Header.Set("Authorization", "Bearer "+botToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := o.hc.Do(req)
	if err != nil {
		return fmt.Errorf("slack auth.revoke: %w", scrub(err, botToken))
	}
	defer resp.Body.Close()
	var out response
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack auth.revoke: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return errors.New("slack auth.revoke: the answer is not JSON")
	}
	if !out.OK && !revokedCodes[out.Error] {
		return fmt.Errorf("slack auth.revoke: %s", out.Error)
	}
	return nil
}

// VerifyEvent implements core.SlackOAuth: Slack's v0 scheme.
func (o *OAuth) VerifyEvent(body []byte, timestamp, signature string, now time.Time) error {
	sec, err := strconv.ParseInt(timestamp, 10, 64)
	if o.cfg.SigningSecret == "" || err != nil {
		return core.ErrBadSignature
	}
	if d := now.Sub(time.Unix(sec, 0)); d > 5*time.Minute || d < -5*time.Minute {
		return fmt.Errorf("%w: the timestamp is too old or too new", core.ErrBadSignature)
	}
	m := hmac.New(sha256.New, []byte(o.cfg.SigningSecret))
	m.Write([]byte("v0:" + timestamp + ":"))
	m.Write(body)
	want := "v0=" + hex.EncodeToString(m.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(signature)) {
		return core.ErrBadSignature
	}
	return nil
}

var _ core.SlackOAuth = (*OAuth)(nil)
