package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	slackadapter "github.com/quantumwake/statefs-slack/internal/adapter/slack"
	"github.com/quantumwake/statefs-slack/internal/app"
	"github.com/quantumwake/statefs-slack/internal/core"
)

func goodAppFlags() slackAppFlags {
	return slackAppFlags{
		ClientID: "1.2", ClientSecret: "client-s3cret", SigningSecret: "signing-s3cret",
		HomeURL: "https://home.statefs.io", PublicURL: "https://slack-gw.statefs.io",
	}
}

func TestSlackAppFlagsValidate(t *testing.T) {
	if err := goodAppFlags().validate(); err != nil {
		t.Fatal(err)
	}
	if err := (slackAppFlags{}).validate(); err != nil {
		t.Fatalf("no client id means Add to Slack is off, not an error: %v", err)
	}
	if (slackAppFlags{}).on() || !goodAppFlags().on() {
		t.Fatal("on() follows the client id")
	}
	for name, mut := range map[string]func(*slackAppFlags){
		"no client secret":               func(f *slackAppFlags) { f.ClientSecret = "" },
		"no signing secret":              func(f *slackAppFlags) { f.SigningSecret = "" },
		"no home URL":                    func(f *slackAppFlags) { f.HomeURL = "" },
		"no public URL":                  func(f *slackAppFlags) { f.PublicURL = "" },
		"a home URL with no host":        func(f *slackAppFlags) { f.HomeURL = "https://" },
		"a home URL that is a path":      func(f *slackAppFlags) { f.HomeURL = "/home" },
		"a home URL of another scheme":   func(f *slackAppFlags) { f.HomeURL = "javascript:alert(1)" },
		"a public URL of plain http":     func(f *slackAppFlags) { f.PublicURL = "http://slack-gw.statefs.io" },
		"a public URL with a path":       func(f *slackAppFlags) { f.PublicURL = "https://slack-gw.statefs.io/x" },
		"a home URL with a secret in it": func(f *slackAppFlags) { f.HomeURL = "https://u:p@home.statefs.io" },
	} {
		f := goodAppFlags()
		mut(&f)
		err := f.validate()
		if err == nil {
			t.Errorf("%s: validate worked", name)
			continue
		}
		for _, secret := range []string{"client-s3cret", "signing-s3cret"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error holds a secret: %v", name, err)
			}
		}
	}
	// plain http is allowed for a local address (the kind e2e)
	f := goodAppFlags()
	f.PublicURL = "http://slack-gw.statefs.localhost:8503"
	f.HomeURL = "http://home.statefs.localhost:8503"
	if err := f.validate(); err != nil {
		t.Fatalf("a .localhost public URL: %v", err)
	}
}

func TestSlackAppFlagsBuildTheAdapter(t *testing.T) {
	f := goodAppFlags()
	o := f.oauth("https://slack.com/api")
	u, _ := url.Parse(o.AuthorizeURL("st"))
	if u.Host != "slack.com" || u.Query().Get("redirect_uri") != "https://slack-gw.statefs.io/slack/oauth/callback" || u.Query().Get("client_id") != "1.2" {
		t.Fatalf("authorize: %s", u)
	}
	scopes := strings.Split(u.Query().Get("scope"), ",")
	for _, want := range []string{"channels:read", "channels:history", "channels:join", "groups:read", "groups:history", "chat:write", "chat:write.customize", "users:read", "commands"} {
		found := false
		for _, s := range scopes {
			found = found || s == want
		}
		if !found {
			t.Errorf("the scopes %v lack %s", scopes, want)
		}
	}
	if len(scopes) != 9 {
		t.Errorf("the scopes are %v: exactly the nine of SPEC-0003 §5 (no im or mpim)", scopes)
	}
	f.PublicURL = "https://slack-gw.statefs.io/"
	if got := f.callbackURL(); got != "https://slack-gw.statefs.io/slack/oauth/callback" {
		t.Fatalf("callbackURL = %s", got)
	}
	f.AuthorizeURL = "http://fake/t/acme/oauth/v2/authorize"
	if u := f.oauth("http://fake/api").AuthorizeURL("x"); !strings.HasPrefix(u, "http://fake/t/acme/oauth/v2/authorize?") {
		t.Fatalf("the authorize base: %s", u)
	}
}

func TestGatewayAPIRefusesAnIncompleteSlackApp(t *testing.T) {
	var out, errb bytes.Buffer
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv(envDirectory, "http://directory.example")
	t.Setenv(envSealingKeys, "k1="+key)
	t.Setenv(envSealingID, "k1")
	t.Setenv(envDatabaseURL, "postgres://x:y@127.0.0.1:1/z")
	t.Setenv("SLACK_CLIENT_SECRET", "")
	t.Setenv("SLACK_SIGNING_SECRET", "")
	err := run(context.Background(), []string{"gateway", "api", "--slack-client-id", "1.2"}, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), "--slack-client-secret") {
		t.Fatalf("a client id with no secrets: %v", err)
	}
	t.Setenv("SLACK_CLIENT_SECRET", "client-s3cret")
	err = run(context.Background(), []string{"gateway", "api", "--slack-client-id", "1.2"}, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), "--slack-signing-secret") {
		t.Fatalf("a client id with no signing secret: %v", err)
	}
	if strings.Contains(errb.String(), "client-s3cret") || strings.Contains(out.String(), "client-s3cret") {
		t.Fatal("the client secret was printed")
	}
}

// Add to Slack on the real adapters of the directory (the directory fake),
// with the fake Slack app: install, callback, and the organization that
// results.
func TestAddToSlackThroughTheDirectory(t *testing.T) {
	d := newDirFake(t)
	admin := d.tenant("initech", true)
	oauth := core.NewFakeSlackOAuth("signing-secret")
	oauth.Grants["code-1"] = core.OAuthGrant{TeamID: "T1", TeamName: "Initech", BotUserID: "U0BOT", BotToken: "xoxb-oauth-1"}
	a := newTestAPIWithApp(t, d.srv.URL, &slackApp{oauth: oauth, installs: core.NewFakeInstalls(), inbox: core.NewFakeInbox(), homeURL: "https://home.example/"})

	code, added := call(t, "POST", d.srv.URL+"/api/v1/tenant/members", admin, map[string]any{"username": "slack-gateway-initech", "kind": "service", "create_only": true})
	if code != 200 {
		t.Fatalf("addMember: %d %v", code, added)
	}
	user, _ := added["username"].(string)
	code, minted := call(t, "POST", d.srv.URL+"/api/v1/tenant/enroll-tokens", admin, map[string]any{"username": user, "caps": []string{"read", "write"}})
	if code != 200 {
		t.Fatalf("enrollToken: %d %v", code, minted)
	}
	code, out := call(t, "POST", a.srv.URL+"/v1/slack/install", admin, map[string]any{"enroll_url": minted["enroll_url"], "username": user})
	if code != 200 {
		t.Fatalf("install: %d %v", code, out)
	}
	au, _ := url.Parse(out["authorize_url"].(string))
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).
		Get(a.srv.URL + "/slack/oauth/callback?code=code-1&state=" + au.Query().Get("state"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 302 || loc.Host != "home.example" || loc.Query().Get("plugin") != "slack" || len(loc.Query().Get("finish")) != 43 {
		t.Fatalf("callback: %d %s, want home with a finish handle", resp.StatusCode, loc)
	}
	if _, err := a.orgs.Get(bg, "id-initech"); err == nil {
		t.Fatal("the callback connected the organization: only the finish may")
	}
	code, out = call(t, "POST", a.srv.URL+"/v1/slack/install/finish", admin, map[string]any{"finish": loc.Query().Get("finish")})
	if code != 200 || out["connected"] != true || out["team_name"] != "Initech" {
		t.Fatalf("finish: %d %v", code, out)
	}
	org, err := a.orgs.Get(bg, "id-initech")
	if err != nil || org.TeamID != "T1" || !org.HTTPEvents() || org.CreatedBy == "" {
		t.Fatalf("the organization: %+v, %v", org, err)
	}
	id := a.identityOf(t, org.Tenant)
	if id.Username != user || id.Username != "initech.slack-gateway-initech" {
		t.Fatalf("the identity file is for %q, want the member the directory named (%q)", id.Username, user)
	}
	// the key was enrolled at the directory: the one use of the URL
	if n := d.keysOf(user); n != 1 {
		t.Fatalf("%d keys of %s at the directory, want 1", n, user)
	}
	// events: a signed url_verification is answered through the real stack
	body := []byte(`{"type":"url_verification","challenge":"hello"}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req, _ := http.NewRequest("POST", a.srv.URL+"/slack/events", bytes.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", oauth.Sign(body, ts))
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	if r2.StatusCode != 200 || !strings.Contains(string(b), `"challenge":"hello"`) {
		t.Fatalf("events: %d %s", r2.StatusCode, b)
	}
}

func TestAddToSlackIsOffWithNoApp(t *testing.T) {
	d := newDirFake(t)
	a := newTestAPI(t, d.srv.URL)
	for _, rt := range [][2]string{{"POST", "/v1/slack/install"}, {"POST", "/v1/slack/install/finish"}, {"GET", "/slack/oauth/callback"}, {"POST", "/slack/events"}} {
		req, _ := http.NewRequest(rt[0], a.srv.URL+rt[1], strings.NewReader("{}"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("%s %s answered %d with no client id, want 404", rt[0], rt[1], resp.StatusCode)
		}
	}
}

// An organization that Add to Slack installed reads the inbox; one with
// its own app keeps Socket Mode.
func TestTheListenerFollowsTheOrganization(t *testing.T) {
	inbox := core.NewFakeInbox()
	f := orgFactory{log: slog.New(slog.NewTextHandler(io.Discard, nil)), inbox: inbox}
	sl := slackadapter.NewClient(slackadapter.ClientConfig{APIURL: "http://127.0.0.1:1", BotToken: "xoxb-1"})
	installed := app.OrgSpec{Org: core.Org{Tenant: "t1", TeamID: "T1"}}
	own := app.OrgSpec{Org: core.Org{Tenant: "t2", TeamID: "T2", SealedAppToken: []byte("sealed")}, AppToken: "xapp-2"}
	if _, ok := f.listener(sl, nil, installed, f.log).(*slackadapter.InboxListener); !ok {
		t.Fatal("an installed organization has no inbox listener")
	}
	if _, ok := f.listener(sl, nil, own, f.log).(*slackadapter.Listener); !ok {
		t.Fatal("an organization with its own app has no Socket Mode listener")
	}
}

// newTestAPIWithApp is newTestAPI with Add to Slack on.
func newTestAPIWithApp(t *testing.T, directory string, sa *slackApp) *testAPI {
	t.Helper()
	a := &testAPI{orgs: core.NewFakeOrgs(), sealer: core.NewFakeSealer("k1")}
	check := &core.FakeSlackCheck{Bot: "xoxb-1", App: "xapp-1", Team: core.TeamInfo{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT"}}
	h := gatewayHandler(gatewayhttp.Config{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, directory, check, a.orgs, a.sealer, core.SystemClock{}, sa)
	a.srv = httptest.NewServer(h)
	t.Cleanup(a.srv.Close)
	return a
}

func TestGatewayAPIRefusesNegativeProxyHops(t *testing.T) {
	var out, errb bytes.Buffer
	t.Setenv(envDirectory, "http://directory.example")
	if err := run(context.Background(), []string{"gateway", "api", "--slack-names-per-minute", "0"}, &out, &errb); err == nil || !strings.Contains(err.Error(), "--slack-names-per-minute") {
		t.Errorf("no names in a minute = %v", err)
	}
	err := run(context.Background(), []string{"gateway", "api", "--trusted-proxy-hops", "-1"}, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), "--trusted-proxy-hops") {
		t.Fatalf("a negative hop count: %v", err)
	}
}
