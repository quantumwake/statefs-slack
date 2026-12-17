package gatewayhttp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// talkAPI is the API with acme connected and one link, and sam, a person of
// acme who is not an admin.
func talkAPI(t *testing.T, mut func(*gatewayhttp.Config)) *api {
	t.Helper()
	a := newAPI(t, mut)
	if r := a.connect(t, "admin-a", "xoxb-a", "xapp-a"); r.status != 200 {
		t.Fatalf("connect: %d %s", r.status, r.body)
	}
	a.admins.Seat("ta", core.Member{Username: "sam", Kind: core.KindPerson})
	if err := a.orgs.PutLink(bg, core.LinkRecord{Tenant: "ta", Conversation: "talk", ConversationID: "conv-1", Channel: "C1"}); err != nil {
		t.Fatal(err)
	}
	return a
}

// noOwnApp makes acme an organization that came by Add to Slack.
func (a *api) noOwnApp(t *testing.T) {
	t.Helper()
	org, err := a.orgs.Get(bg, "ta")
	if err != nil {
		t.Fatal(err)
	}
	org.SealedAppToken = nil
	if err := a.orgs.Put(bg, org); err != nil {
		t.Fatal(err)
	}
}

// command sends a slash command, signed as Slack signs it.
func (a *api) command(t *testing.T, form url.Values) reply {
	t.Helper()
	return a.fromSlack(t, "/slack/commands", form.Encode())
}

func typed(text string) url.Values {
	return url.Values{"team_id": {"TA"}, "user_id": {"U1"}, "command": {"/statefs"}, "text": {text}, "response_url": {"https://hooks.slack.com/commands/1"}}
}

// connectCode types /statefs connect and answers the code in the link.
func (a *api) connectCode(t *testing.T) string {
	t.Helper()
	r := a.command(t, typed("connect"))
	m := r.json(t)
	_, rest, ok := strings.Cut(m["text"].(string), homeURL+"#code=")
	code, org, _ := strings.Cut(rest, "&org=")
	if r.status != 200 || m["response_type"] != "ephemeral" || !ok || len(code) != core.TokenLen || !strings.HasPrefix(org, "acme") {
		t.Fatalf("/statefs connect: %d %s", r.status, r.body)
	}
	if strings.Contains(a.logs.String(), code) {
		t.Fatal("the code is in the log")
	}
	return code
}

func (r reply) list(t *testing.T) []map[string]any {
	t.Helper()
	var l []map[string]any
	if err := json.Unmarshal(r.body, &l); err != nil || l == nil {
		t.Fatalf("not a JSON list: %d %s", r.status, r.body)
	}
	return l
}

func TestConnectAPersonAndLetThemTalk(t *testing.T) {
	a := talkAPI(t, nil)
	code := a.connectCode(t)
	body := `{"code":"` + code + `"}`

	r := a.call(t, "POST", "/v1/slack/people/lookup", "member-a", body)
	m := r.json(t)
	if r.status != 200 || m["slack_user"] != "U1" || m["name"] != "Sam" || m["image"] != "https://img/u1" || m["team"] != "TA" || m["team_name"] != "Acme" ||
		m["organization"] != "acme" || m["member"] != "sam" || m["expires_at"] == nil || len(m) != 8 {
		t.Fatalf("lookup: %d %s", r.status, r.body)
	}
	if l := a.call(t, "GET", "/v1/slack/people", "admin-a", "").list(t); len(l) != 0 {
		t.Fatalf("lookup connected somebody: %v", l)
	}
	if r := a.call(t, "POST", "/v1/slack/people", "member-a", body); r.status != 200 || r.json(t)["member"] != "sam" || r.json(t)["slack_user"] != "U1" {
		t.Fatalf("confirm: %d %s", r.status, r.body)
	}
	wantError(t, a.call(t, "POST", "/v1/slack/people", "member-a", body), 410, "code_expired")
	if said := a.replies.Said(); len(said) != 1 || !strings.Contains(said[0].Text, "*sam* of acme") {
		t.Fatalf("Slack was told %+v", said)
	}
	l := a.call(t, "GET", "/v1/slack/people", "admin-a", "").list(t)
	if len(l) != 1 || l[0]["slack_user"] != "U1" || l[0]["member"] != "sam" || l[0]["name"] != "Sam" || l[0]["connected_at"] == nil {
		t.Fatalf("people: %v", l)
	}
	if l := a.call(t, "GET", "/v1/slack/users?q=fox", "admin-a", "").list(t); len(l) != 1 || l[0]["real_name"] != "Sam Fox" || l[0]["member"] != "sam" {
		t.Fatalf("users: %v", l)
	}
	if r := a.call(t, "GET", "/v1/slack/links/talk/users?q=sam", "admin-a", ""); r.json(t)["loading"] != false || !strings.Contains(string(r.body), `"slack_user":"U1"`) {
		t.Fatalf("users of the link: %s", r.body)
	}
	wantError(t, a.call(t, "GET", "/v1/slack/links/nothing/users?q=sam", "admin-a", ""), 404, "link_not_found")
	if l := a.call(t, "GET", "/v1/slack/users?q=eve", "admin-a", "").list(t); len(l) != 1 || l[0]["member"] != nil {
		t.Fatalf("users: %v", l)
	}

	const perms = "/v1/slack/links/talk/permissions"
	talk := func(r reply) map[string]any {
		t.Helper()
		m, _ := r.json(t)["talk"].(map[string]any)
		if r.status != 200 || m == nil {
			t.Fatalf("permissions: %d %s", r.status, r.body)
		}
		return m
	}
	if m := talk(a.call(t, "GET", perms, "admin-a", "")); m["mode"] != "nobody" || m["changed_by"] != nil || m["changed_at"] != nil || len(m["users"].([]any)) != 0 {
		t.Fatalf("the default: %v", m)
	}
	m = talk(a.call(t, "PUT", perms, "admin-a", `{"talk":{"mode":"selected","users":[{"slack_user":"U1","member":"sam"},{"slack_user":"U2","member":null}]}}`))
	users := m["users"].([]any)
	if m["mode"] != "selected" || m["changed_by"] != "dana" || m["changed_at"] == nil || len(users) != 2 {
		t.Fatalf("after PUT: %v", m)
	}
	if u := users[0].(map[string]any); u["slack_user"] != "U1" || u["member"] != "sam" || u["connected"] != "sam" || u["name"] != "Sam" {
		t.Fatalf("a selected person: %v", u)
	}
	if u := users[1].(map[string]any); u["slack_user"] != "U2" || u["member"] != nil || u["connected"] != nil {
		t.Fatalf("a waiting person: %v", u)
	}
	if !strings.Contains(a.logs.String(), "an admin changed the permissions of a link") {
		t.Fatal("the change is not in the log")
	}
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{"talk":{"mode":"selected","users":[{"slack_user":"U2","member":"sam"}]}}`), 409, "selection_changed")
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{"talk":{"mode":"everyone"}}`), 400, "bad_request")
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{}`), 400, "bad_request")
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{`), 400, "bad_request")
	for _, method := range []string{"GET", "PUT"} {
		wantError(t, a.call(t, method, "/v1/slack/links/nothing/permissions", "admin-a", `{"talk":{"mode":"all"}}`), 404, "link_not_found")
	}

	// the admin of another organization sees and changes nothing of acme
	if r := a.connect(t, "admin-b", "xoxb-b", "xapp-b"); r.status != 200 {
		t.Fatal(r.status)
	}
	if l := a.call(t, "GET", "/v1/slack/people", "admin-b", "").list(t); len(l) != 0 {
		t.Fatalf("another organization sees %v", l)
	}
	wantError(t, a.call(t, "PUT", perms, "admin-b", `{"talk":{"mode":"all"}}`), 404, "link_not_found")

	for range 2 { // again is fine
		if r := a.call(t, "DELETE", "/v1/slack/people/U1", "admin-a", ""); r.status != http.StatusNoContent || len(r.body) != 0 {
			t.Fatalf("remove: %d %s", r.status, r.body)
		}
	}
	m = talk(a.call(t, "GET", perms, "admin-a", ""))
	if u := m["users"].([]any)[0].(map[string]any); u["member"] != "sam" || u["connected"] != nil {
		t.Fatalf("a person who disconnected: %v", u)
	}
}

func TestConnectPageRefusals(t *testing.T) {
	a := talkAPI(t, func(c *gatewayhttp.Config) { c.Clock = core.SystemClock{} })
	a.admins.Allow("blind", core.Principal{Tenant: "ta", TenantSlug: "acme", Username: "blind", Caps: []string{"write"}})
	a.admins.Allow("hank", core.Principal{Tenant: "tb", TenantSlug: "globex", Username: "hank", Caps: []string{"read"}})
	a.admins.Seat("tb", core.Member{Username: "hank", Kind: core.KindPerson})
	body := `{"code":"` + a.connectCode(t) + `"}`
	for _, path := range []string{"/v1/slack/people/lookup", "/v1/slack/people"} {
		wantError(t, a.call(t, "POST", path, "", body), 401, "unauthorized")
		wantError(t, a.call(t, "POST", path, "", body, "Authorization", "Basic abc"), 401, "unauthorized")
		wantError(t, a.call(t, "POST", path, "junk", body), 401, "unauthorized")
		wantError(t, a.call(t, "POST", path, "blind", body), 403, "not_a_person")
		wantError(t, a.call(t, "POST", path, "hank", body), 403, "wrong_tenant")
		wantError(t, a.call(t, "POST", path, "member-a", `{"code":"x"}`), 410, "code_expired")
		wantError(t, a.call(t, "POST", path, "member-a", `{"code":1}`), 400, "bad_request")
	}
	if err := a.people.PutPerson(bg, core.Person{Tenant: "ta", Team: "TA", SlackUser: "U2", Member: "sam", ConnectedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	wantError(t, a.call(t, "POST", "/v1/slack/people", "member-a", body), 409, "member_taken")
	// the limit is by person: sam has spent the calls, hank has not
	var last reply
	for range 11 {
		last = a.call(t, "POST", "/v1/slack/people/lookup", "member-a", `{"code":"x"}`)
	}
	wantError(t, last, 429, "rate_limited")
	if last.header.Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	// (a confirm spends the code, also one that is refused as member_taken)
	wantError(t, a.call(t, "POST", "/v1/slack/people/lookup", "hank", body), 410, "code_expired")
}

func TestSlackFailuresOfTheSettings(t *testing.T) {
	a := talkAPI(t, nil)
	wantError(t, a.call(t, "GET", "/v1/slack/users?q=", "admin-a", ""), 400, "bad_request")
	a.slack.Err = &core.RateLimitError{After: 7 * time.Second}
	r := a.call(t, "GET", "/v1/slack/users?q=sam", "admin-a", "")
	wantError(t, r, 429, "rate_limited")
	if r.header.Get("Retry-After") != "7" {
		t.Fatalf("Retry-After = %q", r.header.Get("Retry-After"))
	}
	for path, method := range map[string]string{"/v1/slack/people": "GET", "/v1/slack/people/U1": "DELETE", "/v1/slack/users?q=x": "GET", "/v1/slack/links/talk/permissions": "GET"} {
		wantError(t, a.call(t, method, path, "admin-b", ""), 409, "not_connected")
	}
}

// The words of a search and a save that the channel of the link limits.
func TestTheChannelOfTheLinkLimitsThePeople(t *testing.T) {
	a := talkAPI(t, nil)
	a.slack.In = map[string][]string{"C1": {"U1"}}
	const perms, search = "/v1/slack/links/talk/permissions", "/v1/slack/links/talk/users?q=sam"
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{"talk":{"mode":"selected","users":[{"slack_user":"U2","member":null}]}}`), 409, "not_in_channel")
	set := func(change func(*core.FakeSlackPeople)) { a.slack.Set(change) }
	set(func(f *core.FakeSlackPeople) { f.UserErr = &core.RateLimitError{After: time.Minute} })
	if r := a.call(t, "GET", search, "admin-a", ""); r.status != 200 || strings.TrimSpace(string(r.body)) != `{"loading":true,"users":[]}` {
		t.Errorf("a search while names load: %d %s", r.status, r.body)
	}
	wantError(t, a.call(t, "GET", "/v1/slack/users?q=sam", "admin-a", ""), 409, "names_loading")
	set(func(f *core.FakeSlackPeople) { f.UserErr, f.In = nil, map[string][]string{} })
	a.clock.Advance(6 * time.Minute)
	wantError(t, a.call(t, "GET", search, "admin-a", ""), 409, "not_member")
	set(func(f *core.FakeSlackPeople) { f.Err = core.ErrPrivateChannel })
	wantError(t, a.call(t, "GET", search, "admin-a", ""), 409, "private")
	p := gatewayhttp.Description()
	for _, code := range []string{"not_in_channel", "names_loading", "not_member", "private"} {
		if p.Errors[code] == "" {
			t.Errorf("home has no words for %s", code)
		}
	}
	if p.LinkPermissions.Search.Path != "/v1/slack/links/{conversation}/users?q={q}" || p.People.Search.Path != "/v1/slack/users?q={q}" {
		t.Errorf("the searches: %+v, %+v", p.LinkPermissions.Search, p.People.Search)
	}
}

func TestSlashCommands(t *testing.T) {
	a := talkAPI(t, nil)
	if r := a.command(t, typed("")); r.status != 200 || !strings.Contains(r.json(t)["text"].(string), "/statefs connect") {
		t.Fatalf("help: %d %s", r.status, r.body)
	}
	if r := a.command(t, url.Values{"ssl_check": {"1"}}); r.status != 200 || len(r.body) != 0 {
		t.Fatalf("ssl_check: %d %s", r.status, r.body)
	}
	wantError(t, a.command(t, url.Values{"text": {"connect"}}), 400, "bad_request")
	a.people.SetErr(core.ErrRateLimited)
	if r := a.command(t, typed("connect")); r.status != 200 || !strings.Contains(r.json(t)["text"].(string), "Try again in a minute") {
		t.Fatalf("a failure: %d %s", r.status, r.body)
	}
	a.people.SetErr(nil)
	ts, junk := strconv.FormatInt(a.clock.Now().Unix(), 10), "%zz"
	wantError(t, a.call(t, "POST", "/slack/commands", "", junk, "X-Slack-Request-Timestamp", ts, "X-Slack-Signature", a.oauth.Sign([]byte(junk), ts)), 400, "bad_request")

	// nothing happens without Slack's signature over these very bytes
	body := typed("connect").Encode()
	old := strconv.FormatInt(a.clock.Now().Add(-6*time.Minute).Unix(), 10)
	for name, hdr := range map[string][]string{
		"no signature":     nil,
		"another secret":   {"X-Slack-Request-Timestamp", ts, "X-Slack-Signature", core.NewFakeSlackOAuth("other").Sign([]byte(body), ts)},
		"another body":     {"X-Slack-Request-Timestamp", ts, "X-Slack-Signature", a.oauth.Sign([]byte(typed("help").Encode()), ts)},
		"an old signature": {"X-Slack-Request-Timestamp", old, "X-Slack-Signature", a.oauth.Sign([]byte(body), old)},
	} {
		if r := a.call(t, "POST", "/slack/commands", "", body, hdr...); r.status != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
}

// fromSlack posts a form that Slack signed.
func (a *api) fromSlack(t *testing.T, path, body string) reply {
	t.Helper()
	ts := strconv.FormatInt(a.clock.Now().Unix(), 10)
	return a.call(t, "POST", path, "", body, "X-Slack-Request-Timestamp", ts, "X-Slack-Signature", a.oauth.Sign([]byte(body), ts), "Content-Type", "application/x-www-form-urlencoded")
}

func TestAskOverHTTP(t *testing.T) {
	const session = "25fde3bf-8c08-4b6a-957b-23feaf07ee33"
	a := talkAPI(t, nil)
	now := a.clock.Now()
	if err := errors.Join(
		a.people.PutPerson(bg, core.Person{Tenant: "ta", Team: "TA", SlackUser: "U1", Member: "sam", ConnectedAt: now}),
		a.people.SetPermissions(bg, "ta", "TA", "talk", map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedAt: now}}),
		a.people.PutAgents(bg, "ta", "talk", []core.Agent{{Handle: "coder-two", Session: session, LastActive: now}})); err != nil {
		t.Fatal(err)
	}
	a.noOwnApp(t)
	c := typed("ask coder-two hello")
	c.Set("channel_id", "C1")
	c.Set("trigger_id", "trig")
	if r := a.command(t, c); r.status != 200 || len(r.body) != 0 {
		t.Fatalf("/statefs ask: %d %s", r.status, r.body)
	}
	if o := a.forms.Opened(); len(o) != 1 || o[0].Session != session || o[0].Text != "hello" || o[0].Channel != "C1" {
		t.Fatalf("%+v", o)
	}

	send := func(q core.Ask) reply {
		b, _ := json.Marshal(q)
		return a.fromSlack(t, "/slack/interactions", url.Values{"payload": {string(b)}}.Encode())
	}
	q := core.Ask{ID: "V1", Team: "TA", Channel: "C1", User: "U1", Session: session, Text: "hello"}
	rows := a.inbox.Len()
	if r := send(q); r.status != 200 || len(r.body) != 0 || a.inbox.Len() != rows+1 {
		t.Fatalf("send: %d %s, %d rows", r.status, r.body, a.inbox.Len())
	}
	wrong := func(r reply, field, want string) {
		t.Helper()
		m := r.json(t)
		e, _ := m["errors"].(map[string]any)
		if text, _ := e[field].(string); r.status != 200 || m["response_action"] != "errors" || len(e) != 1 || !strings.Contains(text, want) {
			t.Fatalf("%d %s, want %q on %s", r.status, r.body, want, field)
		}
	}
	noText := q
	noText.Text = ""
	wrong(send(noText), core.AskFieldText, "Write your question")
	a.inbox.SetErr(errors.New("down"))
	wrong(send(q), core.AskFieldText, "Try again in a minute")
	a.inbox.SetErr(nil)
	noUser := q
	noUser.User = ""
	wantError(t, send(noUser), 400, "bad_request")
	if r := a.fromSlack(t, "/slack/interactions", "payload=other"); r.status != 200 || len(r.body) != 0 {
		t.Fatalf("another payload: %d %s", r.status, r.body)
	}
	wantError(t, a.call(t, "POST", "/slack/interactions", "", "payload=%7B%7D"), 401, "bad_signature")
	if a.inbox.Len() != rows+1 {
		t.Fatalf("%d rows", a.inbox.Len())
	}
}

func TestTalkToAgentsOff(t *testing.T) {
	a := talkAPI(t, func(c *gatewayhttp.Config) { c.People = nil })
	for _, rt := range [][2]string{{"GET", "/v1/slack/people"}, {"POST", "/v1/slack/people"}, {"GET", "/v1/slack/links/talk/permissions"}} {
		if r := a.call(t, rt[0], rt[1], "admin-a", `{}`); r.status != 404 && r.status != 405 {
			t.Errorf("%v: %d %s", rt, r.status, r.body)
		}
	}
	if r := a.command(t, typed("connect")); r.status != 404 {
		t.Errorf("a command: %d", r.status)
	}
	if m := a.call(t, "GET", "/v1/plugin", "", "").json(t); m["people"] != nil || m["link_permissions"] != nil {
		t.Errorf("the description offers it: %v", m)
	}
	// with no statefs Slack app there is no command, and the settings stay
	a = talkAPI(t, func(c *gatewayhttp.Config) { c.Install, c.Events = nil, nil })
	if r := a.command(t, typed("connect")); r.status != 404 {
		t.Errorf("a command with no app: %d", r.status)
	}
	if r := a.call(t, "GET", "/v1/slack/links/talk/permissions", "admin-a", ""); r.status != 200 {
		t.Errorf("the settings with no app: %d %s", r.status, r.body)
	}
}

func TestThePluginDescribesTalkToAgents(t *testing.T) {
	a := talkAPI(t, nil)
	var p gatewayhttp.Plugin
	if err := json.Unmarshal(a.call(t, "GET", "/v1/plugin", "", "").body, &p); err != nil {
		t.Fatal(err)
	}
	if p.People == nil || p.LinkPermissions == nil || len(p.LinkPermissions.Items) != 6 || p.LinkPermissions.Items[0].Name != "talk" || p.LinkPermissions.Items[1].Name != "approve" || p.LinkPermissions.Items[2].Name != "instruct" {
		t.Fatalf("%+v", p)
	}
	instruct := p.LinkPermissions.Items[2]
	if instruct.Label != "Instruct" || !reflect.DeepEqual(instruct.Includes, []string{"talk", "approve"}) || p.LinkPermissions.Items[0].Includes != nil || p.LinkPermissions.Items[1].Includes != nil {
		t.Fatalf("the item Instruct: %+v", instruct)
	}
	for _, word := range []string{"ordinary work", "includes Talk and Approve", "controls their Slack account"} {
		if !strings.Contains(instruct.Help, word) {
			t.Errorf("the help of Instruct has no %q: %s", word, instruct.Help)
		}
	}
	for i, name := range []string{"merge", "release", "delete"} {
		it := p.LinkPermissions.Items[3+i]
		if it.Name != name || it.Parent != "instruct" || it.Includes != nil || it.Label == "" || !strings.Contains(it.Help, "all connected members") || !strings.Contains(it.Help, "Instruct") {
			t.Errorf("the item %s: %+v", name, it)
		}
	}
	if instruct.Parent != "" {
		t.Errorf("Instruct has a parent: %+v", instruct)
	}
	if !reflect.DeepEqual(p.LinkPermissions.Set.Body, []string{"talk", "approve", "instruct", "merge", "release", "delete"}) {
		t.Fatalf("the PUT takes %v", p.LinkPermissions.Set.Body)
	}
	// every call that it names is a route
	for _, c := range []gatewayhttp.Call{p.People.Connect.Lookup, p.People.Connect.Confirm, p.People.List, p.People.Search, p.People.Remove, p.LinkPermissions.Get, p.LinkPermissions.Set} {
		path := strings.NewReplacer("{slack_user}", "U1", "{q}", "x", "{conversation}", "talk").Replace(c.Path)
		if r := a.call(t, c.Method, path, "junk", `{}`); r.status != 401 {
			t.Errorf("%s %s = %d, want a route that refuses a junk token", c.Method, path, r.status)
		}
	}
	for _, code := range []string{"code_expired", "wrong_tenant", "member_taken", "not_a_person", "selection_changed", "link_not_found"} {
		if p.Errors[code] == "" {
			t.Errorf("no words for the error %s", code)
		}
	}
	// a browser may PUT
	r := a.call(t, "OPTIONS", "/v1/slack/links/talk/permissions", "", "", "Origin", home, "Access-Control-Request-Method", "PUT", "Access-Control-Request-Headers", "authorization, content-type")
	if !strings.Contains(r.header.Get("Access-Control-Allow-Methods"), "PUT") {
		t.Errorf("CORS: %d %v", r.status, r.header)
	}
}

func TestThePermissionsOfALinkAreSetTogetherOrAlone(t *testing.T) {
	a := talkAPI(t, nil)
	const perms = "/v1/slack/links/talk/permissions"
	modes := func(r reply) string {
		t.Helper()
		m := r.json(t)
		talk, _ := m["talk"].(map[string]any)
		approve, _ := m["approve"].(map[string]any)
		instruct, _ := m["instruct"].(map[string]any)
		if r.status != 200 || talk == nil || approve == nil || instruct == nil || len(m) != 6 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		return fmt.Sprint(talk["mode"], ",", approve["mode"], ",", instruct["mode"])
	}
	for _, c := range [][2]string{
		{``, "nobody,nobody,nobody"},
		{`{"approve":{"mode":"selected","users":[{"slack_user":"U2","member":null}]}}`, "nobody,selected,nobody"},
		{`{"talk":{"mode":"all"}}`, "all,selected,nobody"}, // a page that knows only Talk changes only Talk
		{`{"instruct":{"mode":"all"}}`, "all,selected,all"},
		// a page of before Instruct sends talk and approve: instruct stays
		{`{"talk":{"mode":"nobody"},"approve":{"mode":"all"}}`, "nobody,all,all"},
		{`{"talk":{"mode":"all"},"approve":{"mode":"nobody"}}`, "all,nobody,all"},
		// a page that sends every item
		{`{"talk":{"mode":"all"},"approve":{"mode":"all"},"instruct":{"mode":"selected","users":[{"slack_user":"U2","member":null}]}}`, "all,all,selected"},
		{`{"instruct":{"mode":"nobody"}}`, "all,all,nobody"},
	} {
		method := "PUT"
		if c[0] == "" {
			method = "GET"
		}
		if got := modes(a.call(t, method, perms, "admin-a", c[0])); got != c[1] {
			t.Fatalf("%s %s = %s, want %s", method, c[0], got, c[1])
		}
	}
	// one is wrong: none is stored
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{"talk":{"mode":"nobody"},"instruct":{"mode":"everyone"}}`), 400, "bad_request")
	if got := modes(a.call(t, "GET", perms, "admin-a", "")); got != "all,all,nobody" {
		t.Fatalf("after a refused change: %s", got)
	}
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{}`), 400, "bad_request")
	wantError(t, a.call(t, "PUT", perms, "member-a", `{"instruct":{"mode":"all"}}`), 403, "forbidden")
	wantError(t, a.call(t, "PUT", perms, "member-a", `{"approve":{"mode":"all"}}`), 403, "forbidden")
}

func TestAClickGoesToTheWorker(t *testing.T) {
	a := talkAPI(t, nil)
	a.noOwnApp(t)
	send := func(payload string) reply {
		return a.fromSlack(t, "/slack/interactions", url.Values{"payload": {payload}}.Encode())
	}
	click := `{"id":"c1","team":"TA","channel":"C1","ts":"1.2","user":"U1","question":"01J6AAAAAAAAAAAAAAAAAAAA30","decided":"approved"}`
	rows := a.inbox.Len()
	for range 2 {
		if r := send(click); r.status != 200 || len(r.body) != 0 || a.inbox.Len() != rows+1 {
			t.Fatalf("%d %s, %d rows", r.status, r.body, a.inbox.Len()-rows)
		}
	}
	wantError(t, send(strings.Replace(click, `"U1"`, `""`, 1)), 400, "bad_request")
	a.inbox.SetErr(errors.New("down"))
	wantError(t, send(click), 503, "unavailable") // Slack shows it at the button
	a.inbox.SetErr(nil)
	wantError(t, a.call(t, "POST", "/slack/interactions", "", url.Values{"payload": {click}}.Encode()), 401, "bad_signature")
}

// merge, release and delete are set like the others, and a body that does not
// name them (an older page) never changes them.
func TestTheSubPermissionsAreSetAndKeptByAnOlderPage(t *testing.T) {
	a := talkAPI(t, nil)
	const perms = "/v1/slack/links/talk/permissions"
	got := func(r reply) map[string]string {
		t.Helper()
		m := r.json(t)
		out := map[string]string{}
		for _, k := range []string{"merge", "release", "delete"} {
			one, _ := m[k].(map[string]any)
			if r.status != 200 || one == nil {
				t.Fatalf("%d %s", r.status, r.body)
			}
			out[k] = fmt.Sprint(one["mode"])
		}
		return out
	}
	r := got(a.call(t, "PUT", perms, "admin-a", `{"merge":{"mode":"all"},"delete":{"mode":"selected","users":[{"slack_user":"U2","member":null}]}}`))
	if r["merge"] != "all" || r["release"] != "nobody" || r["delete"] != "selected" {
		t.Fatalf("%v", r)
	}
	// an older page sends talk, approve and instruct only
	r = got(a.call(t, "PUT", perms, "admin-a", `{"talk":{"mode":"all"},"approve":{"mode":"all"},"instruct":{"mode":"all"}}`))
	if r["merge"] != "all" || r["release"] != "nobody" || r["delete"] != "selected" {
		t.Fatalf("an older page changed them: %v", r)
	}
	wantError(t, a.call(t, "PUT", perms, "admin-a", `{"release":{"mode":"everyone"}}`), 400, "bad_request")
	wantError(t, a.call(t, "PUT", perms, "member-a", `{"merge":{"mode":"all"}}`), 403, "forbidden")
}

// When Slack asks to wait, the list of channels and a new link say so, with
// Slack's time. They are not a failure of the gateway.
func TestSlackAsksToWait(t *testing.T) {
	a := talkAPI(t, nil)
	a.check["ta"].Err = &core.RateLimitError{After: 9 * time.Second}
	for _, r := range []reply{
		a.call(t, "GET", "/v1/slack/channels", "admin-a", ""),
		a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"new","channel":"C2"}`),
	} {
		wantError(t, r, 429, "rate_limited")
		if r.header.Get("Retry-After") != "9" {
			t.Errorf("Retry-After = %q", r.header.Get("Retry-After"))
		}
	}
}

// The link that creates the app has the whole manifest, without its
// comments.
func TestTheCreateLinkHasTheManifestWithoutComments(t *testing.T) {
	u, err := url.Parse(gatewayhttp.Description().Advanced.Create.URL)
	if err != nil {
		t.Fatal(err)
	}
	sent := u.Query().Get("manifest_yaml")
	file, err := os.ReadFile("manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	if err := errors.Join(yaml.Unmarshal([]byte(sent), &got), yaml.Unmarshal(file, &want)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the link creates another app:\n%v\nwant\n%v", got, want)
	}
	if strings.Contains(sent, "# ") || len(u.String()) > 2944 {
		t.Errorf("the link has %d characters:\n%s", len(u.String()), sent)
	}
}
