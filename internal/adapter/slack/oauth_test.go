package slack

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

func oauthConfig(api string) OAuthConfig {
	return OAuthConfig{
		ClientID: "1.2", ClientSecret: "client-s3cret", SigningSecret: "signing-s3cret",
		RedirectURI: "https://slack-gw.statefs.io/slack/oauth/callback",
		Scopes:      []string{"channels:read", "chat:write"}, APIURL: api,
	}
}

// the real adapter, with the fake Slack behind it, against the contract
func TestOAuthConformance(t *testing.T) {
	coretest.SlackOAuth(t, func(t *testing.T) coretest.SlackOAuthEnv {
		fs := fakeslack.New()
		t.Cleanup(fs.Close)
		fs.SetOAuthApp("1.2", "client-s3cret")
		fs.SetTeam("T0ACME", "Acme")
		o := NewOAuth(oauthConfig(fs.URL))
		// the Allow page gives the code, as the admin's browser would carry it
		hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := hc.Get(strings.TrimSuffix(fs.URL, "api/") + "oauth/v2/authorize?" + url.Values{
			"client_id": {"1.2"}, "redirect_uri": {"https://slack-gw.statefs.io/slack/oauth/callback"}, "state": {"s"}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		loc, _ := url.Parse(resp.Header.Get("Location"))
		return coretest.SlackOAuthEnv{
			O: o, Sign: func(body []byte, ts string) string { return core.SlackSignature("signing-s3cret", ts, body) },
			Code: loc.Query().Get("code"), BadCode: "code-nope-9",
			Want: core.OAuthGrant{TeamID: "T0ACME", TeamName: "Acme", BotUserID: "U0BOT", BotToken: "xoxb-fake-oauth"},
			Revoked: func(token string) bool {
				_, err := NewClient(ClientConfig{BotToken: token, APIURL: fs.URL}).Team(context.Background())
				return errors.Is(err, core.ErrAuthRevoked)
			},
		}
	})
}

func TestOAuthAuthorizeURL(t *testing.T) {
	o := NewOAuth(oauthConfig("https://slack.com/api"))
	u, err := url.Parse(o.AuthorizeURL("st4te"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "https" || u.Host != "slack.com" || u.Path != "/oauth/v2/authorize" ||
		q.Get("client_id") != "1.2" || q.Get("scope") != "channels:read,chat:write" || q.Get("state") != "st4te" ||
		q.Get("redirect_uri") != "https://slack-gw.statefs.io/slack/oauth/callback" || q.Has("user_scope") {
		t.Fatalf("AuthorizeURL = %s", u)
	}
	if strings.Contains(u.String(), "client-s3cret") || strings.Contains(u.String(), "signing-s3cret") {
		t.Fatal("a secret is in the authorize address")
	}
	cfg := oauthConfig("https://slack.com/api")
	cfg.AuthorizeURL = "http://fake.example/t/acme/oauth/v2/authorize"
	if got := NewOAuth(cfg).AuthorizeURL("x"); !strings.HasPrefix(got, "http://fake.example/t/acme/oauth/v2/authorize?") {
		t.Fatalf("a set authorize base is not used: %s", got)
	}
}

func TestOAuthExchangeFailuresAndSecrets(t *testing.T) {
	ctx := context.Background()
	var seen string
	cases := map[string]struct {
		status int
		body   string
		want   error // nil: an error that is not ErrOAuthRefused
	}{
		"slack refuses the code":    {200, `{"ok":false,"error":"invalid_code"}`, core.ErrOAuthRefused},
		"a bad redirect":            {200, `{"ok":false,"error":"bad_redirect_uri"}`, core.ErrOAuthRefused},
		"slack is down":             {502, `<html>bad gateway</html>`, nil},
		"not JSON":                  {200, `nope`, nil},
		"no bot token":              {200, `{"ok":true,"team":{"id":"T1","name":"A"},"bot_user_id":"U1"}`, nil},
		"a user token, not a bot's": {200, `{"ok":true,"access_token":"xoxp-1","token_type":"user","team":{"id":"T1","name":"A"},"bot_user_id":"U1"}`, nil},
		"no team":                   {200, `{"ok":true,"access_token":"xoxb-1","token_type":"bot","bot_user_id":"U1"}`, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				seen = r.Header.Get("Authorization") + "|" + string(b)
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			_, err := NewOAuth(oauthConfig(srv.URL)).Exchange(ctx, "the-code")
			switch {
			case err == nil:
				t.Fatal("Exchange answered no error")
			case c.want != nil && !errors.Is(err, c.want):
				t.Fatalf("Exchange = %v, want %v", err, c.want)
			case c.want == nil && errors.Is(err, core.ErrOAuthRefused):
				t.Fatalf("Exchange = %v: a failure of Slack must not be taken for a refused code", err)
			}
			for _, secret := range []string{"client-s3cret", "signing-s3cret"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("the error holds a secret: %v", err)
				}
			}
		})
	}
	// what Slack is sent: the code, the redirect address, and the credentials as HTTP Basic
	if !strings.HasPrefix(seen, "Basic ") || !strings.Contains(seen, "code=the-code") || !strings.Contains(seen, "redirect_uri=") || strings.Contains(seen, "client-s3cret") {
		t.Fatalf("the request to Slack: %q", seen)
	}
	// the server is gone
	if _, err := NewOAuth(oauthConfig("http://127.0.0.1:1")).Exchange(ctx, "c"); err == nil || errors.Is(err, core.ErrOAuthRefused) || strings.Contains(err.Error(), "client-s3cret") {
		t.Fatalf("Exchange with no server = %v", err)
	}
}

func TestOAuthVerifyEventWithTheWrongSecret(t *testing.T) {
	o := NewOAuth(oauthConfig("https://slack.com/api"))
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"a":1}`)
	ts := "1800000000"
	if err := o.VerifyEvent(body, ts, core.SlackSignature("another-secret", ts, body), now); !errors.Is(err, core.ErrBadSignature) {
		t.Fatalf("a wrong secret = %v", err)
	}
	if err := o.VerifyEvent(body, ts, core.SlackSignature("signing-s3cret", ts, body), now); err != nil {
		t.Fatalf("the right secret = %v", err)
	}
	// an app with no signing secret accepts nothing, even a signature made with the empty secret
	cfg := oauthConfig("https://slack.com/api")
	cfg.SigningSecret = ""
	if err := NewOAuth(cfg).VerifyEvent(body, ts, core.SlackSignature("", ts, body), now); !errors.Is(err, core.ErrBadSignature) {
		t.Fatalf("no signing secret = %v", err)
	}
}

func TestClientJoin(t *testing.T) {
	fs, c := newWorld(t)
	fs.AddChannel(fakeslack.Channel{ID: "COUT", Name: "out"})
	if err := c.Join(bg, "COUT"); err != nil {
		t.Fatal(err)
	}
	if ch, _ := c.Channel(bg, "COUT"); !ch.Member {
		t.Fatal("the bot is not a member after Join")
	}
	if err := c.Join(bg, "G1"); err == nil {
		t.Fatal("Join of a private channel answered no error")
	}
	if err := c.Join(bg, "CNO"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Join of no channel = %v, want ErrNotFound", err)
	}
	var _ core.Joiner = c
}

// An Enterprise Grid install for all workspaces is answered with its
// token, marked, so that the core refuses it and gives the token back.
func TestOAuthExchangeMarksAnEnterpriseInstall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"access_token":"xoxb-grid","token_type":"bot","enterprise":{"id":"E1"},"team":null,"bot_user_id":"U1","is_enterprise_install":true}`))
	}))
	defer srv.Close()
	g, err := NewOAuth(oauthConfig(srv.URL)).Exchange(context.Background(), "c")
	if err != nil || !g.Enterprise || g.BotToken != "xoxb-grid" {
		t.Fatalf("Exchange = %+v, %v; want the token, marked Enterprise", g, err)
	}
}

func TestOAuthRevoke(t *testing.T) {
	ctx := context.Background()
	var seen string
	for name, c := range map[string]struct {
		status int
		body   string
		ok     bool
	}{
		"revoked":           {200, `{"ok":true,"revoked":true}`, true},
		"already gone":      {200, `{"ok":false,"error":"token_revoked"}`, true},
		"not a valid token": {200, `{"ok":false,"error":"invalid_auth"}`, true},
		"another error":     {200, `{"ok":false,"error":"fatal_error"}`, false},
		"slack is down":     {502, `<html>`, false},
		"not JSON":          {200, `nope`, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization")
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			err := NewOAuth(oauthConfig(srv.URL)).Revoke(ctx, "xoxb-new-1")
			if (err == nil) != c.ok {
				t.Fatalf("Revoke = %v, want ok %v", err, c.ok)
			}
			if err != nil && strings.Contains(err.Error(), "xoxb-new-1") {
				t.Fatalf("the error holds the token: %v", err)
			}
			if seen != "POST /auth.revoke Bearer xoxb-new-1" {
				t.Fatalf("the request: %q", seen)
			}
		})
	}
	if err := NewOAuth(oauthConfig("http://127.0.0.1:1")).Revoke(ctx, "xoxb-new-1"); err == nil || strings.Contains(err.Error(), "xoxb-new-1") {
		t.Fatalf("Revoke with no server = %v", err)
	}
}
