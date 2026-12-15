package gatewayhttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// startInstall asks for an install as admin-a and answers the state that
// went into Slack's address.
func (a *api) startInstall(t *testing.T) string {
	t.Helper()
	r := a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good","username":"slack-gateway-acme"}`)
	if r.status != 200 {
		t.Fatalf("install: %d %s", r.status, r.body)
	}
	u, err := url.Parse(r.json(t)["authorize_url"].(string))
	if err != nil || u.Query().Get("state") == "" {
		t.Fatalf("authorize_url: %s", r.body)
	}
	return u.Query().Get("state")
}

// noFollow gets a path without following the redirect.
func (a *api) noFollow(t *testing.T, path string, hdr ...string) (int, *url.URL) {
	t.Helper()
	req, _ := http.NewRequest("GET", a.srv.URL+path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	return resp.StatusCode, loc
}

// wantHome checks that a callback went to the home URL, and with which result.
func wantHome(t *testing.T, status int, loc *url.URL, result, code string) {
	t.Helper()
	if status != http.StatusFound || loc == nil || loc.Scheme != "https" || loc.Host != "home.example" || loc.Path != "/" {
		t.Fatalf("the callback answered %d, %v; want a 302 to %s", status, loc, homeURL)
	}
	q := loc.Query()
	if q.Get("plugin") != "slack" || q.Get("result") != result || q.Get("code") != code || len(q) != map[bool]int{true: 3, false: 2}[code != ""] {
		t.Fatalf("the return address is %v, want plugin=slack result=%s code=%q", loc, result, code)
	}
}

func TestInstallStartsAnInstall(t *testing.T) {
	a := newAPI(t, nil)
	r := a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good","username":"slack-gateway-acme"}`)
	if r.status != 200 || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("install: %d %s %v", r.status, r.body, r.header)
	}
	m := r.json(t)
	u, _ := url.Parse(m["authorize_url"].(string))
	if len(m) != 1 || u.Host != "slack.test" || u.Query().Get("client_id") != "1.2" || len(u.Query().Get("state")) != 43 {
		t.Fatalf("the answer: %s", r.body)
	}
	if hashes := a.installs.Hashes(); len(hashes) != 1 || hashes[0] != core.StateHash(u.Query().Get("state")) {
		t.Fatalf("stored %v: want the hash of the state, only", hashes)
	}
	if strings.Contains(a.logs.String(), u.Query().Get("state")) {
		t.Fatal("the state is in the log")
	}
}

func TestInstallRefusals(t *testing.T) {
	a := newAPI(t, nil)
	wantError(t, a.call(t, "POST", "/v1/slack/install", "", `{}`), 401, "unauthorized")
	wantError(t, a.call(t, "POST", "/v1/slack/install", "member-a", `{}`), 403, "forbidden")
	wantError(t, a.call(t, "POST", "/v1/slack/install", "admin-a", `not json`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/install", "admin-a", `{}`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://evil.example/enroll#good"}`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good","username":"root"}`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/install?tenant=tb", "admin-a", `{"enroll_url":"https://d/enroll#good"}`), 403, "forbidden")
	a.admins.MembersErr = core.ErrNotAdmin
	wantError(t, a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good"}`), 403, "forbidden")
	a.admins.MembersErr = core.ErrUnauthorized
	wantError(t, a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good"}`), 401, "unauthorized")
	a.admins.MembersErr = nil
	if n := len(a.installs.Hashes()); n != 0 {
		t.Fatalf("%d installs were stored by refused calls", n)
	}
	a.installs.Err = io.ErrUnexpectedEOF
	wantError(t, a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good"}`), 500, "internal")
}

func TestInstallIsLimitedForEachOrganization(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.ChangesPerMinute = 2 })
	body := `{"enroll_url":"https://d/enroll#good"}`
	for range 2 {
		if r := a.call(t, "POST", "/v1/slack/install", "admin-a", body); r.status != 200 {
			t.Fatalf("install: %d %s", r.status, r.body)
		}
	}
	r := a.call(t, "POST", "/v1/slack/install", "admin-a", body)
	wantError(t, r, 429, "rate_limited")
	if secs, _ := strconv.Atoi(r.header.Get("Retry-After")); secs < 1 {
		t.Fatalf("Retry-After = %q", r.header.Get("Retry-After"))
	}
	// the other organization has its own bucket
	if r := a.call(t, "POST", "/v1/slack/install", "admin-b", `{"enroll_url":"https://d/enroll#good-globex"}`); r.status != 200 {
		t.Fatalf("org b: %d %s", r.status, r.body)
	}
}

func TestCallbackThenFinishConnects(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	state := a.startInstall(t)
	// no bearer: it is the browser's redirect from Slack
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c1&state="+state)
	handle := wantFinish(t, status, loc)
	if strings.Contains(a.logs.String(), handle) || strings.Contains(a.logs.String(), "c1") {
		t.Fatal("the finish handle or the code is in the log")
	}
	if r := a.finish(t, "admin-a", handle); r.status != 200 {
		t.Fatalf("finish: %d %s", r.status, r.body)
	}
	org, err := a.orgs.Get(context.Background(), "ta")
	if err != nil || org.TeamID != "TA" || org.CreatedBy != "dana" || !org.HTTPEvents() || org.State != core.OrgConnected {
		t.Fatalf("the organization: %+v, %v", org, err)
	}
	if st := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t); st["connected"] != true || st["team_name"] != "Acme" {
		t.Fatalf("state: %v", st)
	}
}

// The redirect goes to the configured home URL and nowhere else, whatever
// the request says.
func TestCallbackRedirectsOnlyToTheHomeURL(t *testing.T) {
	a := newAPI(t, nil)
	state := a.startInstall(t)
	evil := "https://evil.example/steal"
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c1&state="+state+"&redirect="+url.QueryEscape(evil)+"&redirect_uri="+url.QueryEscape(evil)+"&next="+url.QueryEscape(evil)+"&return_to="+url.QueryEscape(evil),
		"Host", "evil.example", "X-Forwarded-Host", "evil.example", "Origin", evil, "Referer", evil)
	wantFinish(t, status, loc)
	// and so on the error paths
	for _, path := range []string{"/slack/oauth/callback?code=x&state=nope&redirect=" + url.QueryEscape(evil), "/slack/oauth/callback?error=access_denied&redirect=" + url.QueryEscape(evil), "/slack/oauth/callback"} {
		status, loc := a.noFollow(t, path, "X-Forwarded-Host", "evil.example")
		if status != http.StatusFound || loc.Host != "home.example" {
			t.Fatalf("%s went to %v (%d)", path, loc, status)
		}
	}
	req, _ := http.NewRequest("GET", a.srv.URL+"/slack/oauth/callback?code=x&state=y", nil)
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Referrer-Policy = %q, Cache-Control = %q: the code and the state are in the address", got, resp.Header.Get("Cache-Control"))
	}
}

func TestCallbackStateWorksOnce(t *testing.T) {
	a := newAPI(t, nil)
	state := a.startInstall(t)
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c1&state="+state)
	wantFinish(t, status, loc)
	status, loc = a.noFollow(t, "/slack/oauth/callback?code=c2&state="+state)
	wantHome(t, status, loc, "error", "invalid_state")
}

func TestCallbackStateExpires(t *testing.T) {
	a := newAPI(t, nil)
	state := a.startInstall(t)
	a.clock.Advance(10 * time.Minute)
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c1&state="+state)
	wantHome(t, status, loc, "error", "invalid_state")
	if n := len(a.installs.Hashes()); n != 0 {
		t.Fatalf("an expired install left %d rows", n)
	}
}

func TestCallbackWithAnUnknownStateOrNoParameters(t *testing.T) {
	a := newAPI(t, nil)
	for _, path := range []string{
		"/slack/oauth/callback", "/slack/oauth/callback?code=c1", "/slack/oauth/callback?state=nope", "/slack/oauth/callback?code=c1&state=nope",
		"/slack/oauth/callback?code=c1&state=" + wellFormed(1), "/slack/oauth/callback?state=" + wellFormed(1),
		"/slack/oauth/callback?code=c1&state=" + strings.Repeat("a", 5000), "/slack/oauth/callback?code=" + strings.Repeat("c", 5000) + "&state=" + wellFormed(1),
	} {
		status, loc := a.noFollow(t, path)
		wantHome(t, status, loc, "error", "invalid_state")
	}
}

func TestCallbackCancelled(t *testing.T) {
	a := newAPI(t, nil)
	state := a.startInstall(t)
	status, loc := a.noFollow(t, "/slack/oauth/callback?error=access_denied&state="+state)
	wantHome(t, status, loc, "cancelled", "")
	if n := len(a.installs.Hashes()); n != 0 {
		t.Fatalf("the cancelled install stayed in the store (%d)", n)
	}
	state = a.startInstall(t)
	status, loc = a.noFollow(t, "/slack/oauth/callback?error=something_else&state="+state)
	wantHome(t, status, loc, "error", "oauth_failed")
	// a malformed state on a cancel looks nothing up
	status, loc = a.noFollow(t, "/slack/oauth/callback?error=access_denied&state=x")
	wantHome(t, status, loc, "cancelled", "")
}

// A store that is down: no detail goes to the browser.
func TestCallbackWithTheStoreDown(t *testing.T) {
	a := newAPI(t, nil)
	state := a.startInstall(t)
	a.installs.Err = io.ErrUnexpectedEOF
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c1&state="+state)
	wantHome(t, status, loc, "error", "internal")
	if strings.Contains(loc.String(), "EOF") {
		t.Fatalf("a detail is in the return address: %v", loc)
	}
}

func TestCallbackIsLimitedForAllCallers(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.CallbackPerMinute = 3 })
	var results []string
	for i := range 5 {
		status, loc := a.noFollow(t, "/slack/oauth/callback?code=x&state="+wellFormed(i), "X-Forwarded-For", "192.0.2."+strconv.Itoa(i+1))
		if status != http.StatusFound {
			t.Fatalf("status %d", status)
		}
		results = append(results, loc.Query().Get("code"))
	}
	if strings.Join(results, ",") != "invalid_state,invalid_state,invalid_state,rate_limited,rate_limited" {
		t.Fatalf("results: %v", results)
	}
}

func TestCallbackIsGetOnly(t *testing.T) {
	a := newAPI(t, nil)
	if r := a.call(t, "POST", "/slack/oauth/callback?code=x&state=y", "", ""); r.status == http.StatusFound || r.status == 200 {
		t.Fatalf("POST callback: %d", r.status)
	}
}

// ---- events ---------------------------------------------------------------

func (a *api) signed(t *testing.T, body string, sig func(body []byte, ts string) string) reply {
	t.Helper()
	ts := strconv.FormatInt(a.clock.Now().Unix(), 10)
	return a.call(t, "POST", "/slack/events", "", body, "X-Slack-Request-Timestamp", ts, "X-Slack-Signature", sig([]byte(body), ts), "Content-Type", "application/json")
}

func (a *api) event(t *testing.T, body string) reply { return a.signed(t, body, a.oauth.Sign) }

func (a *api) connectOAuth(t *testing.T) {
	t.Helper()
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	if r := a.finish(t, "admin-a", a.callbackHandle(t, "c1")); r.status != 200 {
		t.Fatalf("finish: %d %s", r.status, r.body)
	}
}

const msg = `{"type":"event_callback","team_id":"TA","event_id":"Ev1","event":{"type":"message","channel":"C1","user":"U1","text":"hi","ts":"1.1"}}`

func TestEventsAnswerTheChallenge(t *testing.T) {
	a := newAPI(t, nil)
	r := a.event(t, `{"type":"url_verification","challenge":"abc123","token":"x"}`)
	if r.status != 200 || r.json(t)["challenge"] != "abc123" || !strings.HasPrefix(r.header.Get("Content-Type"), "application/json") {
		t.Fatalf("challenge: %d %s %v", r.status, r.body, r.header)
	}
}

func TestEventsStoreAnEventOnce(t *testing.T) {
	a := newAPI(t, nil)
	a.connectOAuth(t)
	for range 2 {
		if r := a.event(t, msg); r.status != 200 {
			t.Fatalf("event: %d %s", r.status, r.body)
		}
	}
	rows, _ := a.inbox.Next(context.Background(), "ta", 10)
	if len(rows) != 1 || rows[0].EventID != "Ev1" || rows[0].Team != "TA" {
		t.Fatalf("the inbox: %+v: a repeated event id must be ignored", rows)
	}
}

func TestEventsOfAnUnknownTeamAreDropped(t *testing.T) {
	a := newAPI(t, nil)
	a.connectOAuth(t)
	r := a.event(t, strings.Replace(msg, `"TA"`, `"TNOBODY"`, 1))
	if r.status != 200 {
		t.Fatalf("an unknown team answered %d: Slack would send it again", r.status)
	}
	if a.inbox.Len() != 0 {
		t.Fatal("an event of an unknown team is in the inbox")
	}
}

// the signature is checked first, and everything that is not Slack's is a 401
func TestEventsNeedASlackSignature(t *testing.T) {
	a := newAPI(t, nil)
	a.connectOAuth(t)
	now := a.clock.Now()
	stamp := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	other := core.NewFakeSlackOAuth("another-secret")
	post := func(body string, hdr ...string) reply { return a.call(t, "POST", "/slack/events", "", body, hdr...) }
	cases := map[string]reply{
		"no headers":         post(msg),
		"no signature":       post(msg, "X-Slack-Request-Timestamp", stamp(0)),
		"no timestamp":       post(msg, "X-Slack-Signature", a.oauth.Sign([]byte(msg), stamp(0))),
		"a bad signature":    post(msg, "X-Slack-Request-Timestamp", stamp(0), "X-Slack-Signature", "v0=abcdef"),
		"a wrong secret":     post(msg, "X-Slack-Request-Timestamp", stamp(0), "X-Slack-Signature", other.Sign([]byte(msg), stamp(0))),
		"an old timestamp":   post(msg, "X-Slack-Request-Timestamp", stamp(-6*time.Minute), "X-Slack-Signature", a.oauth.Sign([]byte(msg), stamp(-6*time.Minute))),
		"body tampering":     post(strings.Replace(msg, `"hi"`, `"yo"`, 1), "X-Slack-Request-Timestamp", stamp(0), "X-Slack-Signature", a.oauth.Sign([]byte(msg), stamp(0))),
		"not JSON, unsigned": post("not json at all"),
	}
	for name, r := range cases {
		if r.status != http.StatusUnauthorized {
			t.Errorf("%s: %d %s, want 401", name, r.status, r.body)
		}
	}
	if a.inbox.Len() != 0 {
		t.Fatal("an unsigned event reached the inbox")
	}
}

// not JSON but signed: 400 (Slack signs only JSON)
func TestEventsRefuseASignedBodyThatIsNotAnEvent(t *testing.T) {
	a := newAPI(t, nil)
	if r := a.event(t, "not json"); r.status != http.StatusBadRequest {
		t.Fatalf("a signed body that is not JSON: %d", r.status)
	}
}

func TestEventsBodyIsCappedAt1MiB(t *testing.T) {
	a := newAPI(t, nil)
	big := `{"type":"event_callback","pad":"` + strings.Repeat("x", 1<<20) + `"}`
	if r := a.event(t, big); r.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("a body over 1 MiB: %d", r.status)
	}
	// 1 MiB exactly is read (and then refused as not an event)
	exact := `{"type":"event_callback","pad":"` + strings.Repeat("x", (1<<20)-len(`{"type":"event_callback","pad":""}`)) + `"}`
	if len(exact) != 1<<20 {
		t.Fatal("the test body is not 1 MiB")
	}
	if r := a.event(t, exact); r.status != http.StatusBadRequest {
		t.Fatalf("a body of 1 MiB: %d", r.status)
	}
}

func TestEventsHaveAGlobalLimit(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.EventsPerMinute = 3 })
	var got []int
	for range 5 {
		got = append(got, a.event(t, `{"type":"url_verification","challenge":"c"}`).status)
	}
	if got[0] != 200 || got[1] != 200 || got[2] != 200 || got[3] != 429 || got[4] != 429 {
		t.Fatalf("statuses %v, want 200 x3 then 429", got)
	}
	// a request with no signature costs no token: it is refused first
	if r := a.call(t, "POST", "/slack/events", "", "{}"); r.status != 401 {
		t.Fatalf("unsigned over the limit: %d, want 401", r.status)
	}
}

func TestEventsAreOnlyPOST(t *testing.T) {
	a := newAPI(t, nil)
	if r := a.call(t, "GET", "/slack/events", "", ""); r.status == 200 {
		t.Fatal("GET /slack/events answered 200")
	}
}

// Without a client id the install route and Slack's routes do not exist.
func TestAddToSlackRoutesAre404WithoutAClientID(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.Install, c.Events = nil, nil })
	for _, rt := range [][3]string{
		{"POST", "/v1/slack/install", "admin-a"}, {"POST", "/v1/slack/install/finish", "admin-a"}, {"GET", "/slack/oauth/callback?code=x&state=y", ""}, {"POST", "/slack/events", ""},
	} {
		wantError(t, a.call(t, rt[0], rt[1], rt[2], `{}`), 404, "not_found")
	}
	var p map[string]any
	_ = json.Unmarshal(a.call(t, "GET", "/v1/plugin", "", "").body, &p)
	if _, ok := p["install"]; ok {
		t.Fatalf("the description offers Add to Slack although the routes are off: %v", p["install"])
	}
	if p["advanced"] == nil {
		t.Fatal("the description has no advanced part")
	}
	// the rest of the API is as before
	if r := a.connect(t, "admin-a", "xoxb-a", "xapp-a"); r.status != 200 {
		t.Fatalf("connect: %d %s", r.status, r.body)
	}
}

func TestPluginDescribesAddToSlack(t *testing.T) {
	a := newAPI(t, nil)
	r := a.call(t, "GET", "/v1/plugin", "", "")
	var p map[string]any
	if err := json.Unmarshal(r.body, &p); err != nil {
		t.Fatal(err)
	}
	var want any
	_ = json.Unmarshal([]byte(`{"label":"Add to Slack","method":"POST","path":"/v1/slack/install","body":["enroll_url","username"],"redirect":"authorize_url",`+
		`"help":"Slack asks you to allow statefs in your workspace. Then you come back here.","finish":{"method":"POST","path":"/v1/slack/install/finish","param":"finish"}}`), &want)
	if !reflect.DeepEqual(p["install"], want) {
		t.Fatalf("install = %v, want %v", p["install"], want)
	}
	adv, _ := p["advanced"].(map[string]any)
	if adv["label"] != "Use your own Slack app" {
		t.Fatalf("advanced.label = %v", adv["label"])
	}
	for _, key := range []string{"settings", "connect", "create_app"} {
		if adv[key] == nil {
			t.Errorf("advanced.%s is missing", key)
		}
		if _, ok := p[key]; ok {
			t.Errorf("%s is still at the top of the description", key)
		}
	}
	if len(adv) != 4 {
		t.Errorf("advanced has the keys %v, want label, settings, connect and create_app", adv)
	}
	connect, _ := adv["connect"].(map[string]any)
	if connect["path"] != "/v1/slack/connect" || connect["name"] != "connect" || connect["label"] != "Connect" {
		t.Fatalf("advanced.connect keeps its keys: %v", connect)
	}
	// reconnect, disconnect, state, choices and link_actions stay where they were
	for _, key := range []string{"reconnect", "disconnect", "state", "choices", "link_actions", "member", "states", "reasons", "errors"} {
		if p[key] == nil {
			t.Errorf("%s is missing", key)
		}
	}
	// the result words of the return address
	states, _ := p["states"].(map[string]any)
	errs, _ := p["errors"].(map[string]any)
	if states["connected"] == nil || states["cancelled"] == nil {
		t.Errorf("states lacks connected or cancelled: %v", states)
	}
	for _, code := range []string{"invalid_state", "oauth_failed", "team_taken", "enroll_failed", "bridge_member", "rate_limited", "internal", "install_not_yours", "finish_expired", "enterprise_install"} {
		if errs[code] == nil {
			t.Errorf("errors lacks the callback code %s", code)
		}
	}
	// no word holds a placeholder that the page cannot fill: it fills
	// {sponsor} and {channel_name} only
	for code, text := range errs {
		if strings.Contains(text.(string), "{tenant}") {
			t.Errorf("errors.%s holds {tenant}: %s", code, text)
		}
	}
	// the description holds no secret
	if bytes.Contains(r.body, []byte("signing-secret")) || bytes.Contains(r.body, []byte("client_secret")) {
		t.Fatal("a secret is in the description")
	}
}

func TestInstallAnswersARateLimitOfTheDirectory(t *testing.T) {
	a := newAPI(t, nil)
	a.admins.MembersErr = &core.RateLimitError{After: 3 * time.Second}
	r := a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good"}`)
	wantError(t, r, 429, "rate_limited")
	if r.header.Get("Retry-After") != "3" {
		t.Fatalf("Retry-After = %q", r.header.Get("Retry-After"))
	}
}

func TestCallbackWithNoHomeURLDoesNotRedirectAnywhere(t *testing.T) {
	for _, bad := range []string{"", "javascript:alert(1)", "/relative", "https://"} {
		a := newAPI(t, func(c *gatewayhttp.Config) { c.HomeURL = bad })
		status, loc := a.noFollow(t, "/slack/oauth/callback?code=x&state=y")
		if status != http.StatusInternalServerError || (loc != nil && loc.String() != "") {
			t.Errorf("home %q: %d %v, want a 500 and no redirect", bad, status, loc)
		}
	}
	// a home URL with a path and a query keeps both, and the result words are added
	a := newAPI(t, func(c *gatewayhttp.Config) { c.HomeURL = "https://home.example/settings?tab=plugins" })
	_, loc := a.noFollow(t, "/slack/oauth/callback?error=access_denied")
	if loc.Path != "/settings" || loc.Query().Get("tab") != "plugins" || loc.Query().Get("result") != "cancelled" {
		t.Fatalf("return address %v", loc)
	}
}

func TestEventsReportAStoreThatIsDown(t *testing.T) {
	a := newAPI(t, nil)
	a.connectOAuth(t)
	a.inbox.Err = io.ErrUnexpectedEOF
	if r := a.event(t, msg); r.status != http.StatusInternalServerError || strings.Contains(string(r.body), "EOF") {
		t.Fatalf("a store that is down: %d %s", r.status, r.body)
	}
}

// a body that stops in the middle
type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestEventsRefuseABodyThatCannotBeRead(t *testing.T) {
	a := newAPI(t, nil)
	req, _ := http.NewRequest("POST", a.srv.URL+"/slack/events", brokenBody{})
	req.ContentLength = 100
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Fatalf("a broken body answered %d", resp.StatusCode)
		}
	}
}
