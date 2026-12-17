package gatewayhttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/core"
)

var bg = context.Background()

const home = "https://statefs.io"

// api is the handler on the core fakes: two organizations, each with an
// admin, and a member.
type api struct {
	forms   core.FakeAskForms
	srv     *httptest.Server
	revoker *core.FakeRevoker
	orgs    *core.FakeOrgs
	sealer  *core.FakeSealer
	check   map[string]*core.FakeSlackCheck // by tenant
	admins  *core.FakeAdmins
	logs    *bytes.Buffer
	// Add to Slack: the pending installs, the inbox, the fake Slack app
	// (its signing secret is "signing-secret") and the clock of both.
	installs *core.FakeInstalls
	inbox    *core.FakeInbox
	oauth    *core.FakeSlackOAuth
	clock    *core.FakeClock
	// Talk to agents: the store, the people of every workspace, and what
	// the response address of a command was told.
	people  *core.FakePeople
	slack   *core.FakeSlackPeople
	replies *core.FakeWhisperer
}

// homeURL is where the callback sends the admin back to.
const homeURL = "https://home.example/"

func newAPI(t *testing.T, mut func(*gatewayhttp.Config)) *api {
	t.Helper()
	a := &api{orgs: core.NewFakeOrgs(), sealer: core.NewFakeSealer("k1"), logs: &bytes.Buffer{}, revoker: &core.FakeRevoker{}}
	admins := core.NewFakeAdmins()
	admins.Allow("admin-a", core.Principal{Tenant: "ta", TenantSlug: "acme", Username: "dana", IsAdmin: true, Caps: []string{"manage"}})
	admins.Allow("admin-b", core.Principal{Tenant: "tb", TenantSlug: "globex", Username: "eve", IsAdmin: true, Caps: []string{"manage"}})
	admins.Allow("admin-a2", core.Principal{Tenant: "ta", TenantSlug: "acme", Username: "fay", IsAdmin: true, Caps: []string{"manage"}})
	admins.Allow("member-a", core.Principal{Tenant: "ta", TenantSlug: "acme", Username: "sam", Caps: []string{"read"}})
	admins.Seat("ta", core.Member{Username: core.BridgeUsername("acme"), Kind: "service"})
	admins.Seat("tb", core.Member{Username: core.BridgeUsername("globex"), Kind: "service"})
	a.admins = admins

	// One SlackCheck serves both organizations: it picks the workspace by
	// the token, as Slack does.
	a.check = map[string]*core.FakeSlackCheck{
		"ta": {Bot: "xoxb-a", App: "xapp-a", Team: core.TeamInfo{TeamID: "TA", TeamName: "Acme", BotUserID: "UA"}, Chans: []core.Channel{{ID: "C1", Name: "support", Member: true}, {ID: "C2", Name: "random"}, {ID: "G1", Name: "staff", Private: true, Member: true}}},
		"tb": {Bot: "xoxb-b", App: "xapp-b", Team: core.TeamInfo{TeamID: "TB", TeamName: "Globex", BotUserID: "UB"}, Chans: []core.Channel{{ID: "C9", Name: "ops", Member: true}}},
	}
	check := byToken{a.check}
	clock := core.SystemClock{}
	cfg := gatewayhttp.Config{Origins: []string{home}, MaxBody: 2048, LinkWait: 300 * time.Millisecond, Log: slog.New(slog.NewTextHandler(a.logs, nil)), TrustedProxyHops: 1}
	a.installs, a.inbox, a.oauth, a.clock = core.NewFakeInstalls(), core.NewFakeInbox(), core.NewFakeSlackOAuth("signing-secret"), core.NewFakeClock(time.Now())
	// Add to Slack is on unless a test sets cfg.Install to nil (no client id).
	cfg.Install = core.NewInstaller(a.orgs, a.sealer, admins, enrollAny{}, a.installs, a.inbox, a.oauth, core.NewFakeBridgeKey, a.clock).WithDirectory("https://d").WithRevoker(a.revoker)
	cfg.Events = core.NewEvents(a.orgs, a.inbox, a.oauth, a.clock)
	cfg.HomeURL = homeURL
	a.people, a.replies = core.NewFakePeople(a.orgs), &core.FakeWhisperer{}
	a.slack = &core.FakeSlackPeople{Bot: "xoxb-a", People: []core.SlackUser{{ID: "U1", Name: "Sam", RealName: "Sam Fox", Picture: "https://img/u1"}, {ID: "U2", Name: "eve"}}}
	cfg.People = core.NewPeopleDesk(a.orgs, a.people, a.sealer, a.slack, admins, a.replies, func(code, org string) string { return homeURL + "#code=" + code + "&org=" + org }, a.clock).WithAsk(&a.forms, a.inbox)
	if mut != nil {
		mut(&cfg)
	}
	h := gatewayhttp.New(cfg, admins, core.NewConnect(a.orgs, a.sealer, check, admins, enrollAny{}, core.NewFakeBridgeKey, clock).WithRevoker(a.revoker), core.NewLinkAdmin(a.orgs, a.sealer, check, clock))
	a.srv = httptest.NewServer(h)
	t.Cleanup(a.srv.Close)
	return a
}

// byToken is a SlackCheck for several workspaces.
type byToken struct {
	by map[string]*core.FakeSlackCheck
}

func (b byToken) pick(bot string) *core.FakeSlackCheck {
	for _, c := range b.by {
		if c.Bot == bot {
			return c
		}
	}
	return &core.FakeSlackCheck{Bot: "none"}
}

func (b byToken) Check(ctx context.Context, bot, app string) (core.TeamInfo, error) {
	return b.pick(bot).Check(ctx, bot, app)
}

func (b byToken) CheckBot(ctx context.Context, bot string) (core.TeamInfo, error) {
	return b.pick(bot).CheckBot(ctx, bot)
}

func (b byToken) BotChannels(ctx context.Context, bot string) ([]core.Channel, error) {
	return b.pick(bot).BotChannels(ctx, bot)
}

func (b byToken) Channel(ctx context.Context, bot, id string) (core.Channel, error) {
	return b.pick(bot).Channel(ctx, bot, id)
}

// enrollAny enrolls any URL that holds "good", for the slack-gateway of
// globex when the URL names it, else of acme.
type enrollAny struct{}

func (enrollAny) Enroll(_ context.Context, url string, _ []byte, _ []string) (string, error) {
	if !strings.Contains(url, "good") {
		return "", errors.New("spent")
	}
	if strings.Contains(url, "globex") {
		return core.BridgeUsername("globex"), nil
	}
	return core.BridgeUsername("acme"), nil
}

type reply struct {
	status int
	body   []byte
	header http.Header
}

func (r reply) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("not a JSON object: %q", r.body)
	}
	return m
}

func (a *api) call(t *testing.T, method, path, token, body string, hdr ...string) reply {
	t.Helper()
	req, _ := http.NewRequest(method, a.srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{resp.StatusCode, b, resp.Header}
}

func (a *api) connect(t *testing.T, token, bot, app string) reply {
	url := "https://d/enroll#good"
	if token == "admin-b" {
		url += "-globex"
	}
	return a.call(t, "POST", "/v1/slack/connect", token, `{"bot_token":"`+bot+`","app_token":"`+app+`","enroll_url":"`+url+`"}`)
}

func wantError(t *testing.T, r reply, status int, code string) {
	t.Helper()
	m := r.json(t)
	if r.status != status || m["code"] != code || m["error"] == "" {
		t.Fatalf("got %d %s, want %d with code %s", r.status, r.body, status, code)
	}
}

func TestEveryRouteNeedsAnAdmin(t *testing.T) {
	a := newAPI(t, nil)
	routes := [][2]string{
		{"GET", "/v1/slack"}, {"POST", "/v1/slack/connect"}, {"GET", "/v1/slack/channels"},
		{"POST", "/v1/slack/links"}, {"DELETE", "/v1/slack/links/talk"}, {"DELETE", "/v1/slack"}, {"POST", "/v1/slack/reconnect"},
		{"POST", "/v1/slack/install"},
		{"GET", "/v1/slack/people"}, {"DELETE", "/v1/slack/people/U1"}, {"GET", "/v1/slack/users?q=s"},
		{"GET", "/v1/slack/links/talk/permissions"}, {"PUT", "/v1/slack/links/talk/permissions"},
	}
	for _, rt := range routes {
		wantError(t, a.call(t, rt[0], rt[1], "", ""), 401, "unauthorized")
		wantError(t, a.call(t, rt[0], rt[1], "", "", "Authorization", "Basic abc"), 401, "unauthorized")
		wantError(t, a.call(t, rt[0], rt[1], "junk", ""), 401, "unauthorized")
		wantError(t, a.call(t, rt[0], rt[1], "member-a", ""), 403, "forbidden")
	}
	// Nothing was changed by the refused calls.
	if all, _ := a.orgs.All(context.Background()); len(all) != 0 {
		t.Fatalf("a refused call stored %+v", all)
	}
}

func TestOneOrgCannotReachAnother(t *testing.T) {
	a := newAPI(t, nil)
	if r := a.connect(t, "admin-a", "xoxb-a", "xapp-a"); r.status != 200 {
		t.Fatalf("connect a: %d %s", r.status, r.body)
	}
	if r := a.connect(t, "admin-b", "xoxb-b", "xapp-b"); r.status != 200 {
		t.Fatalf("connect b: %d %s", r.status, r.body)
	}
	// Each admin sees only its own org.
	if m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t); m["team_name"] != "Acme" {
		t.Fatalf("a sees %v", m)
	}
	if m := a.call(t, "GET", "/v1/slack", "admin-b", "").json(t); m["team_name"] != "Globex" {
		t.Fatalf("b sees %v", m)
	}
	// Naming the other tenant is a 403, by id or by slug, on every route.
	for _, other := range []string{"tb", "globex"} {
		for _, rt := range [][2]string{{"GET", "/v1/slack"}, {"GET", "/v1/slack/channels"}, {"DELETE", "/v1/slack"}, {"POST", "/v1/slack/links"}, {"POST", "/v1/slack/reconnect"}} {
			wantError(t, a.call(t, rt[0], rt[1]+"?tenant="+other, "admin-a", `{}`), 403, "forbidden")
		}
	}
	// Its own tenant by name is fine.
	if r := a.call(t, "GET", "/v1/slack?tenant=acme", "admin-a", ""); r.status != 200 {
		t.Fatalf("own tenant by slug: %d %s", r.status, r.body)
	}
	if org, err := a.orgs.Get(context.Background(), "tb"); err != nil || org.State != core.OrgConnected {
		t.Fatal("b's record was touched")
	}
}

func TestConnectAndState(t *testing.T) {
	a := newAPI(t, nil)
	if m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t); m["connected"] != false || len(m) != 1 {
		t.Fatalf("before connect: %v", m)
	}
	r := a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	if m := r.json(t); r.status != 200 || m["connected"] != true || m["team_name"] != "Acme" || m["bot"] != "UA" {
		t.Fatalf("connect: %d %s", r.status, r.body)
	}
	m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t)
	if m["connected"] != true || m["team_name"] != "Acme" || m["bot"] != "UA" || m["state"] != "connected" || len(m["links"].([]any)) != 0 {
		t.Fatalf("state: %v", m)
	}
	// The record in the store holds no plain token.
	org, _ := a.orgs.Get(context.Background(), "ta")
	for _, s := range [][]byte{org.SealedBotToken, org.SealedAppToken, org.SealedIdentity} {
		if bytes.Contains(s, []byte("xoxb-a")) || bytes.Contains(s, []byte("xapp-a")) {
			t.Fatal("a plain token is in the record")
		}
	}
}

func TestConnectErrors(t *testing.T) {
	a := newAPI(t, nil)
	wantError(t, a.connect(t, "admin-a", "xoxb-wrong", "xapp-a"), 400, "token_invalid")
	wantError(t, a.connect(t, "admin-a", "nope", "xapp-a"), 400, "token_invalid")
	a.check["ta"].SocketOff = true
	wantError(t, a.connect(t, "admin-a", "xoxb-a", "xapp-a"), 400, "socket_mode_off")
	a.check["ta"].SocketOff = false
	wantError(t, a.call(t, "POST", "/v1/slack/connect", "admin-a", `{"bot_token":"xoxb-a","app_token":"xapp-a","enroll_url":"https://d/enroll#spent"}`), 400, "enroll_failed")
	wantError(t, a.call(t, "POST", "/v1/slack/connect", "admin-a", `{"bot_token":"xoxb-a","app_token":"xapp-a"}`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/connect", "admin-a", `not json`), 400, "bad_request")

	// A workspace that another organization holds.
	if r := a.connect(t, "admin-a", "xoxb-a", "xapp-a"); r.status != 200 {
		t.Fatal(r.body)
	}
	a.check["tb"].Bot, a.check["tb"].App, a.check["tb"].Team = "xoxb-a2", "xapp-a2", a.check["ta"].Team
	wantError(t, a.connect(t, "admin-b", "xoxb-a2", "xapp-a2"), 409, "team_taken")
}

func TestErrorsNeverHoldASecret(t *testing.T) {
	a := newAPI(t, nil)
	secret := "xoxb-SECRETBOT"
	for _, body := range []string{
		`{"bot_token":"` + secret + `","app_token":"xapp-SECRETAPP","enroll_url":"https://d/enroll#good-SECRETURL"}`,
		`{"bot_token":"` + secret + `","app_token":"xapp-a","enroll_url":"https://d/enroll#spent-SECRETURL"}`,
	} {
		r := a.call(t, "POST", "/v1/slack/connect", "admin-a", body)
		for _, s := range []string{"SECRET"} {
			if strings.Contains(string(r.body), s) || strings.Contains(a.logs.String(), s) {
				t.Fatalf("a secret leaked:\nbody %s\nlog %s", r.body, a.logs.String())
			}
		}
	}
	a.orgs.SetErr(errors.New("db failed with password=hunter2 in it"))
	r := a.call(t, "GET", "/v1/slack", "admin-a", "")
	wantError(t, r, 500, "internal")
	if strings.Contains(string(r.body), "hunter2") {
		t.Fatal("an internal error reached the client")
	}
	a.orgs.SetErr(nil)
}

func TestChannelsAndLinks(t *testing.T) {
	a := newAPI(t, nil)
	wantError(t, a.call(t, "GET", "/v1/slack/channels", "admin-a", ""), 409, "not_connected")
	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","channel":"C1"}`), 409, "not_connected")
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")

	var chans []map[string]any
	r := a.call(t, "GET", "/v1/slack/channels", "admin-a", "")
	if err := json.Unmarshal(r.body, &chans); err != nil || len(chans) != 2 || chans[0]["id"] != "C1" || chans[0]["name"] != "support" || chans[0]["private"] != false || chans[1]["id"] != "G1" || chans[1]["private"] != true {
		t.Fatalf("channels: %s", r.body)
	}

	// Nobody reports: the answer is pending after the wait.
	r = a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","channel":"C1"}`)
	if m := r.json(t); r.status != 200 || m["state"] != "pending" {
		t.Fatalf("add: %d %s", r.status, r.body)
	}
	// The worker reports; a second add of the same link answers its state.
	_ = a.orgs.SetLinkState(context.Background(), "ta", "talk", core.LinkRefused, "not_member")
	r = a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","channel":"C1"}`)
	if m := r.json(t); m["state"] != "refused" || m["reason"] != "not_member" {
		t.Fatalf("add again: %s", r.body)
	}
	m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t)
	links := m["links"].([]any)
	if len(links) != 1 || links[0].(map[string]any)["channel_name"] != "support" || links[0].(map[string]any)["state"] != "refused" {
		t.Fatalf("links in state: %v", m)
	}

	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"x","channel":"C404"}`), 400, "channel_not_found")
	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"other","channel":"C1"}`), 409, "channel_taken")
	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"","channel":"C1"}`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `[`), 400, "bad_request")

	if r := a.call(t, "DELETE", "/v1/slack/links/talk", "admin-a", ""); r.status != 204 || len(r.body) != 0 {
		t.Fatalf("remove: %d %s", r.status, r.body)
	}
	if r := a.call(t, "DELETE", "/v1/slack/links/talk", "admin-a", ""); r.status != 204 {
		t.Fatalf("remove again: %d", r.status)
	}
	if links, _ := a.orgs.Links(context.Background(), "ta"); len(links) != 0 {
		t.Fatal("the link is still stored")
	}
}

func TestLinkToAConversationWithASlashAndASpace(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	_ = a.orgs.PutLink(context.Background(), core.LinkRecord{Tenant: "ta", Conversation: "team/talk 1", Channel: "C1", CreatedBy: "x"})
	if r := a.call(t, "DELETE", "/v1/slack/links/team%2Ftalk%201", "admin-a", ""); r.status != 204 {
		t.Fatalf("%d", r.status)
	}
	if links, _ := a.orgs.Links(context.Background(), "ta"); len(links) != 0 {
		t.Fatalf("the link with a slash and a space was not removed: %+v", links)
	}
}

func TestRevokedTokensAreSaidPlainly(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	a.check["ta"].Err = core.ErrTokenInvalid
	wantError(t, a.call(t, "GET", "/v1/slack/channels", "admin-a", ""), 409, "token_invalid")
	a.check["ta"].Err = errors.New("slack is down")
	wantError(t, a.call(t, "GET", "/v1/slack/channels", "admin-a", ""), 500, "internal")
}

func TestDisconnect(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","channel":"C1"}`)
	if r := a.call(t, "DELETE", "/v1/slack", "admin-a", ""); r.status != 204 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if _, err := a.orgs.Get(context.Background(), "ta"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("the record is still there")
	}
	if m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t); m["connected"] != false {
		t.Fatalf("%v", m)
	}
	a.orgs.SetErr(errors.New("down"))
	wantError(t, a.call(t, "DELETE", "/v1/slack", "admin-a", ""), 500, "internal")
	wantError(t, a.call(t, "DELETE", "/v1/slack/links/x", "admin-a", ""), 500, "internal")
}

func TestStateOfADisconnectedOrg(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	ota, _ := a.orgs.Get(context.Background(), "ta")
	_ = a.orgs.SetStateIf(context.Background(), "ta", ota.SealedBotToken, ota.SealedAppToken, ota.SealedIdentity, core.OrgDisconnected, "revoked")
	m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t)
	if m["connected"] != false || m["state"] != "disconnected" || m["reason"] != "revoked" {
		t.Fatalf("%v", m)
	}
}

func TestBodyLimit(t *testing.T) {
	a := newAPI(t, nil)
	big := `{"bot_token":"` + strings.Repeat("x", 4096) + `"}`
	wantError(t, a.call(t, "POST", "/v1/slack/connect", "admin-a", big), 413, "too_large")
	// The token check comes first: a big body with no token never gets read.
	wantError(t, a.call(t, "POST", "/v1/slack/connect", "", big), 401, "unauthorized")
}

func TestCORS(t *testing.T) {
	a := newAPI(t, nil)
	// A preflight from home.
	r := a.call(t, "OPTIONS", "/v1/slack/connect", "", "", "Origin", home, "Access-Control-Request-Method", "POST")
	h := r.header
	if r.status != 204 || h.Get("Access-Control-Allow-Origin") != home || !strings.Contains(h.Get("Access-Control-Allow-Headers"), "Authorization") ||
		!strings.Contains(h.Get("Access-Control-Allow-Methods"), "DELETE") || h.Get("Vary") != "Origin" {
		t.Fatalf("preflight from home: %d %v", r.status, h)
	}
	// A preflight from anyone else is refused, with no CORS headers.
	for _, origin := range []string{"https://evil.example", "https://statefs.io.evil.example", "http://statefs.io", "null", ""} {
		r := a.call(t, "OPTIONS", "/v1/slack/connect", "", "", "Origin", origin)
		if r.status != 403 || r.header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("preflight from %q: %d %v", origin, r.status, r.header)
		}
	}
	// A real call from home gets the header; from another origin it does not.
	r = a.call(t, "GET", "/v1/slack", "admin-a", "", "Origin", home)
	if r.header.Get("Access-Control-Allow-Origin") != home {
		t.Fatal("no CORS header for home")
	}
	r = a.call(t, "GET", "/v1/slack", "admin-a", "", "Origin", "https://evil.example")
	if r.header.Get("Access-Control-Allow-Origin") != "" || r.header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatal("CORS headers for a stranger")
	}
	// An error carries the header too, so that home can read it.
	r = a.call(t, "GET", "/v1/slack", "junk", "", "Origin", home)
	if r.status != 401 || r.header.Get("Access-Control-Allow-Origin") != home {
		t.Fatalf("an error to home: %d %v", r.status, r.header)
	}
}

func TestNoOriginsConfiguredMeansNoCORS(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.Origins = nil })
	r := a.call(t, "OPTIONS", "/v1/slack", "", "", "Origin", home)
	if r.status != 403 {
		t.Fatalf("%d", r.status)
	}
}

func TestProbesAndUnknownRoutes(t *testing.T) {
	var ready error
	a := newAPI(t, func(c *gatewayhttp.Config) { c.Ready = func(context.Context) error { return ready } })
	if r := a.call(t, "GET", "/healthz", "", ""); r.status != 200 {
		t.Fatal("healthz")
	}
	if r := a.call(t, "GET", "/readyz", "", ""); r.status != 200 {
		t.Fatal("readyz")
	}
	ready = errors.New("db down")
	wantError(t, a.call(t, "GET", "/readyz", "", ""), 503, "not_ready")
	wantError(t, a.call(t, "GET", "/v1/nothing", "admin-a", ""), 404, "not_found")
	if r := a.call(t, "PUT", "/v1/slack", "admin-a", ""); r.status != 405 && r.status != 404 {
		t.Fatalf("PUT: %d", r.status)
	}
	b := newAPI(t, nil)
	if r := b.call(t, "GET", "/readyz", "", ""); r.status != 200 {
		t.Fatal("readyz with no check")
	}
}

type brokenAdmins struct{}

func (brokenAdmins) Verify(context.Context, string) (core.Principal, error) {
	return core.Principal{}, errors.New("the directory is down")
}

func (brokenAdmins) Members(context.Context, string) ([]core.Member, error) {
	return nil, errors.New("the directory is down")
}

func TestDirectoryDown(t *testing.T) {
	clock := core.SystemClock{}
	orgs := core.NewFakeOrgs()
	sealer := core.NewFakeSealer("k1")
	h := gatewayhttp.New(gatewayhttp.Config{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, brokenAdmins{},
		core.NewConnect(orgs, sealer, nil, nil, nil, nil, clock), core.NewLinkAdmin(orgs, sealer, nil, clock))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/slack", nil)
	req.Header.Set("Authorization", "Bearer x")
	h.ServeHTTP(rec, req)
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "directory_unavailable") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// GET /v1/plugin describes the plugin, with no token and no secret.
func TestPluginDescription(t *testing.T) {
	a := newAPI(t, nil)
	r := a.call(t, "GET", "/v1/plugin", "", "")
	if r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	var p gatewayhttp.Plugin
	if err := json.Unmarshal(r.body, &p); err != nil {
		t.Fatal(err)
	}
	adv := p.Advanced
	if p.Name != "slack" || p.Description == "" || len(adv.Settings) != 2 || adv.Settings[0].Name != "bot_token" || adv.Settings[1].Name != "app_token" ||
		adv.Settings[0].Type != "secret" || adv.Settings[1].Type != "secret" || adv.Settings[0].Label == "" || adv.Settings[0].Help == "" || adv.Settings[1].Help == "" {
		t.Fatalf("the plugin: %+v", p)
	}
	if !strings.HasPrefix(adv.Create.URL, "https://api.slack.com/apps?new_app=1&manifest_yaml=") || !strings.Contains(adv.Create.URL, "display_name") || len(adv.Create.Steps) < 3 {
		t.Fatalf("create_app: %+v", adv.Create)
	}
	if p.Member.UsernameTemplate != "slack-gateway-{tenant}" || p.Member.Kind != "service" || adv.Connect.Path != "/v1/slack/connect" || adv.Connect.Method != "POST" ||
		p.LinkActions["add"].Path != "/v1/slack/links" || p.LinkActions["remove"].Method != "DELETE" || p.Disconnect.Method != "DELETE" {
		t.Fatalf("actions: %+v", p)
	}
	// Every action the description names is a route of the API.
	for _, act := range []gatewayhttp.Action{p.State, adv.Connect, p.Disconnect, p.Choices[0]} {
		path := strings.ReplaceAll(act.Path, "{conversation}", "x")
		if got := a.call(t, act.Method, path, "", ""); got.status != 401 {
			t.Errorf("%s %s answered %d with no token, want 401", act.Method, path, got.status)
		}
	}
}

func TestEmbeddedManifestIsTheDeployedOne(t *testing.T) {
	deployed, err := os.ReadFile("../../../deploy/slack-app-manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := os.ReadFile("manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(deployed, embedded) {
		t.Fatal("internal/adapter/gatewayhttp/manifest.yaml differs from deploy/slack-app-manifest.yaml: copy it")
	}
}
