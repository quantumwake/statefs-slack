package gatewayhttp_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// The finish step of Add to Slack (SPEC-0003 §3, the security review's
// A1): the callback does not change the code for the bot token. It keeps
// the code sealed under a one-time finish handle, and only the admin who
// started the install, with their own bearer, finishes it.

// wantFinish checks that a callback sent the browser home with a finish
// handle and nothing else, and answers the handle.
func wantFinish(t *testing.T, status int, loc *url.URL) string {
	t.Helper()
	if status != http.StatusFound || loc == nil || loc.Scheme != "https" || loc.Host != "home.example" || loc.Path != "/" {
		t.Fatalf("the callback answered %d, %v; want a 302 to %s", status, loc, homeURL)
	}
	q := loc.Query()
	if q.Get("plugin") != "slack" || len(q.Get("finish")) != 43 || len(q) != 2 {
		t.Fatalf("the return address is %v, want plugin=slack and a finish handle of 43 characters, only", loc)
	}
	return q.Get("finish")
}

// callbackHandle starts an install as admin-a, comes back from Slack with
// code, and answers the finish handle.
func (a *api) callbackHandle(t *testing.T, code string) string {
	t.Helper()
	status, loc := a.noFollow(t, "/slack/oauth/callback?code="+code+"&state="+a.startInstall(t))
	return wantFinish(t, status, loc)
}

// finish is home's call after the return from Slack.
func (a *api) finish(t *testing.T, token, handle string) reply {
	t.Helper()
	return a.call(t, "POST", "/v1/slack/install/finish", token, `{"finish":"`+handle+`"}`)
}

// exchanged tells if Slack was asked to change the code.
func (a *api) exchanged(code string) bool {
	_, left := a.oauth.Grants[code]
	return !left
}

func TestCallbackDoesNotExchangeTheCode(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c1")
	if a.exchanged("c1") {
		t.Fatal("the callback changed the code for the bot token: only the finish call may")
	}
	if _, err := a.orgs.Get(context.Background(), "ta"); err == nil {
		t.Fatal("the callback stored the organization")
	}
	r := a.finish(t, "admin-a", handle)
	if r.status != 200 || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("finish: %d %s", r.status, r.body)
	}
	if m := r.json(t); m["connected"] != true || m["team_name"] != "Acme" || len(m) != 2 {
		t.Fatalf("finish answered %s, want {connected:true, team_name}", r.body)
	}
	if !a.exchanged("c1") {
		t.Fatal("finish did not change the code")
	}
	org, err := a.orgs.Get(context.Background(), "ta")
	if err != nil || org.TeamID != "TA" || org.CreatedBy != "dana" || !org.HTTPEvents() || org.State != core.OrgConnected {
		t.Fatalf("the organization: %+v, %v", org, err)
	}
}

// The attack of the review: an admin of another organization starts an
// install and sends authorize_url to someone of workspace Acme. One click
// on Allow must not put Acme's bot token in the attacker's organization.
func TestFinishRefusesAnInstallOfAnotherOrganization(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c1") // started by admin-a (dana, org ta)
	wantError(t, a.finish(t, "admin-b", handle), 403, "install_not_yours")
	if a.exchanged("c1") {
		t.Fatal("Slack was asked for the bot token on a finish of another organization")
	}
	for _, tenant := range []string{"ta", "tb"} {
		if _, err := a.orgs.Get(context.Background(), tenant); err == nil {
			t.Fatalf("org %s was stored", tenant)
		}
	}
	// the refused finish spent the handle: it cannot be passed on and used later
	wantError(t, a.finish(t, "admin-a", handle), 410, "finish_expired")
}

func TestFinishRefusesAnotherAdminOfTheSameOrganization(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c1") // started by dana
	wantError(t, a.finish(t, "admin-a2", handle), 403, "install_not_yours")
	if a.exchanged("c1") {
		t.Fatal("Slack was asked for the bot token on a finish by another admin")
	}
}

func TestFinishHandleWorksOnce(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c1")
	if r := a.finish(t, "admin-a", handle); r.status != 200 {
		t.Fatalf("finish: %d %s", r.status, r.body)
	}
	wantError(t, a.finish(t, "admin-a", handle), 410, "finish_expired")
}

func TestFinishHandleExpiresAfterFiveMinutes(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c1")
	a.clock.Advance(5 * time.Minute)
	wantError(t, a.finish(t, "admin-a", handle), 410, "finish_expired")
	if a.exchanged("c1") {
		t.Fatal("Slack was asked for the code of an expired finish")
	}
	handle = a.callbackHandle(t, "c1")
	a.clock.Advance(5*time.Minute - time.Second)
	if r := a.finish(t, "admin-a", handle); r.status != 200 {
		t.Fatalf("finish just before the expiry: %d %s", r.status, r.body)
	}
}

func TestFinishNeedsTheAdminsBearer(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c1")
	wantError(t, a.finish(t, "", handle), 401, "unauthorized")
	wantError(t, a.finish(t, "member-a", handle), 403, "forbidden")
	wantError(t, a.call(t, "POST", "/v1/slack/install/finish", "admin-a", `not json`), 400, "bad_request")
	for _, bad := range []string{"", "short", "!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!", handle + "x"} {
		wantError(t, a.finish(t, "admin-a", bad), 400, "bad_request")
	}
	if a.exchanged("c1") {
		t.Fatal("a refused finish changed the code")
	}
	// none of the refusals spent the handle
	if r := a.finish(t, "admin-a", handle); r.status != 200 {
		t.Fatalf("finish: %d %s", r.status, r.body)
	}
}

// Finish reads the members again with the admin's token, as connect does
// (the review's C3): an admin who lost the manage capability between the
// start and the finish cannot finish.
func TestFinishChecksTheAdminAgain(t *testing.T) {
	a := newAPI(t, nil)
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c1")
	a.admins.MembersErr = core.ErrNotAdmin
	wantError(t, a.finish(t, "admin-a", handle), 403, "forbidden")
	if a.exchanged("c1") {
		t.Fatal("Slack was asked for the code although the members check failed")
	}
}

func TestFinishErrorCodes(t *testing.T) {
	a := newAPI(t, nil)
	// Slack refuses the code
	wantError(t, a.finish(t, "admin-a", a.callbackHandle(t, "wrong")), 400, "oauth_failed")
	// a workspace of another organization
	if r := a.connect(t, "admin-b", "xoxb-b", "xapp-b"); r.status != 200 {
		t.Fatalf("connect b: %d %s", r.status, r.body)
	}
	a.oauth.Grants["c2"] = core.OAuthGrant{TeamID: "TB", TeamName: "Globex", BotUserID: "UB", BotToken: "xoxb-oauth-b"}
	wantError(t, a.finish(t, "admin-a", a.callbackHandle(t, "c2")), 409, "team_taken")
	if org, _ := a.orgs.ByTeam(context.Background(), "TB"); org.Tenant != "tb" {
		t.Fatalf("the workspace now belongs to %q", org.Tenant)
	}
	// the enrollment URL was spent between the start and the finish
	a.oauth.Grants["c3"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	r := a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#spent"}`)
	u, _ := url.Parse(r.json(t)["authorize_url"].(string))
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c3&state="+u.Query().Get("state"))
	wantError(t, a.finish(t, "admin-a", wantFinish(t, status, loc)), 400, "enroll_failed")
	// a URL of another member
	a.oauth.Grants["c4"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	r = a.call(t, "POST", "/v1/slack/install", "admin-a", `{"enroll_url":"https://d/enroll#good-globex"}`)
	u, _ = url.Parse(r.json(t)["authorize_url"].(string))
	status, loc = a.noFollow(t, "/slack/oauth/callback?code=c4&state="+u.Query().Get("state"))
	wantError(t, a.finish(t, "admin-a", wantFinish(t, status, loc)), 400, "bridge_member")
	// a store that is down: no detail in the answer
	a.oauth.Grants["c5"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	handle := a.callbackHandle(t, "c5")
	a.orgs.SetErr(io.ErrUnexpectedEOF)
	r = a.finish(t, "admin-a", handle)
	wantError(t, r, 500, "internal")
	if strings.Contains(string(r.body), "EOF") || strings.Contains(string(r.body), "xoxb") {
		t.Fatalf("a detail is in the answer: %s", r.body)
	}
}

// Finish deletes the organization's old inbox rows, so that a stale
// app_uninstalled cannot disconnect the new install (the review's C1).
func TestFinishDeletesTheOrganizationsInboxRows(t *testing.T) {
	a := newAPI(t, nil)
	ctx := context.Background()
	for _, e := range []core.InboxEvent{
		{EventID: "EvOld", Tenant: "ta", Team: "TA", Payload: []byte(`{"type":"event_callback","event":{"type":"app_uninstalled"}}`), ReceivedAt: a.clock.Now()},
		{EventID: "EvB", Tenant: "tb", Team: "TB", Payload: []byte(`{}`), ReceivedAt: a.clock.Now()},
	} {
		if _, err := a.inbox.Add(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	if r := a.finish(t, "admin-a", a.callbackHandle(t, "c1")); r.status != 200 {
		t.Fatalf("finish: %d %s", r.status, r.body)
	}
	if rows, _ := a.inbox.Next(ctx, "ta", 10); len(rows) != 0 {
		t.Fatalf("the old rows of org ta stayed: %+v", rows)
	}
	if rows, _ := a.inbox.Next(ctx, "tb", 10); len(rows) != 1 {
		t.Fatalf("the rows of org tb went too: %+v", rows)
	}
}

// ---- the limits of Slack's two routes (the review's B1 and B2) -----------------------------

// wellFormed answers a state of the right shape (43 characters of
// base64url) that no install holds.
func wellFormed(i int) string {
	h := sha256.Sum256([]byte("state-" + strconv.Itoa(i)))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// A malformed state is refused before any limiter: a flood of them does
// not use up the tokens of the real installs.
func TestCallbackRefusesAMalformedStateBeforeTheLimit(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.CallbackPerMinute = 2 })
	for _, state := range []string{"y", "nope", wellFormed(0)[:42], wellFormed(0) + "A", "!" + wellFormed(0)[1:], "=" + wellFormed(0)[1:], wellFormed(0)[:42] + "/"} {
		status, loc := a.noFollow(t, "/slack/oauth/callback?code=x&state="+url.QueryEscape(state))
		wantHome(t, status, loc, "error", "invalid_state")
	}
	for i := range 2 {
		status, loc := a.noFollow(t, "/slack/oauth/callback?code=x&state="+wellFormed(i))
		wantHome(t, status, loc, "error", "invalid_state")
	}
}

// Only an unknown or expired state spends the global bucket: an install
// that is real still finishes when the bucket is empty.
func TestCallbackGlobalLimitIsSpentOnUnknownStatesOnly(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.CallbackPerMinute = 2 })
	var got []string
	for i := range 3 {
		status, loc := a.noFollow(t, "/slack/oauth/callback?code=x&state="+wellFormed(i), "X-Forwarded-For", "198.51.100."+strconv.Itoa(i+1))
		if status != http.StatusFound {
			t.Fatalf("status %d", status)
		}
		got = append(got, loc.Query().Get("code"))
	}
	if got[0] != "invalid_state" || got[1] != "invalid_state" || got[2] != "rate_limited" {
		t.Fatalf("the unknown states answered %v, want invalid_state x2 then rate_limited", got)
	}
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c1&state="+a.startInstall(t), "X-Forwarded-For", "203.0.113.9")
	wantFinish(t, status, loc)
}

// The callback is limited for each client address too: the right-most
// address of X-Forwarded-For, the one the ingress adds. What the client
// writes to the left of it changes nothing.
func TestCallbackIsLimitedForEachClient(t *testing.T) {
	a := newAPI(t, nil)
	from := func(xff string, i int) string {
		status, loc := a.noFollow(t, "/slack/oauth/callback?code=x&state="+wellFormed(i), "X-Forwarded-For", xff)
		if status != http.StatusFound {
			t.Fatalf("status %d", status)
		}
		return loc.Query().Get("code")
	}
	for i := range 10 {
		if got := from("198.51.100.7", i); got != "invalid_state" {
			t.Fatalf("call %d from one client: %s", i+1, got)
		}
	}
	if got := from("198.51.100.7", 10); got != "rate_limited" {
		t.Fatalf("the 11th call of a client in a minute: %s, want rate_limited", got)
	}
	if got := from("10.0.0.1, 198.51.100.7", 11); got != "rate_limited" {
		t.Fatalf("a spoofed left-most address escaped the limit: %s", got)
	}
	if got := from("198.51.100.8", 12); got != "invalid_state" {
		t.Fatalf("another client was limited: %s", got)
	}
}

// Unsigned requests are refused before the body is read and before the
// limiter, so a flood of them cannot make Slack's real events get 429.
func TestEventsUnsignedFloodDoesNotSpendTheLimit(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.EventsPerMinute = 3 })
	stale := strconv.FormatInt(a.clock.Now().Add(-6*time.Minute).Unix(), 10)
	future := strconv.FormatInt(a.clock.Now().Add(6*time.Minute).Unix(), 10)
	for range 10 {
		for _, hdr := range [][]string{
			nil,
			{"X-Slack-Request-Timestamp", strconv.FormatInt(a.clock.Now().Unix(), 10)},
			{"X-Slack-Signature", "v0=00"},
			{"X-Slack-Request-Timestamp", stale, "X-Slack-Signature", "v0=00"},
			{"X-Slack-Request-Timestamp", future, "X-Slack-Signature", "v0=00"},
			{"X-Slack-Request-Timestamp", "yesterday", "X-Slack-Signature", "v0=00"},
			{"X-Slack-Request-Timestamp", strconv.FormatInt(a.clock.Now().Unix(), 10), "X-Slack-Signature", "v0=forged"},
		} {
			if r := a.call(t, "POST", "/slack/events", "", `{"type":"url_verification","challenge":"c"}`, hdr...); r.status != http.StatusUnauthorized {
				t.Fatalf("an unsigned request %v: %d %s, want 401", hdr, r.status, r.body)
			}
		}
	}
	var got []int
	for range 4 {
		got = append(got, a.event(t, `{"type":"url_verification","challenge":"c"}`).status)
	}
	if got[0] != 200 || got[1] != 200 || got[2] != 200 || got[3] != 429 {
		t.Fatalf("the signed requests after the flood: %v, want 200 x3 then 429", got)
	}
}

// A request with no signature is refused before its body is read: even a
// body over the cap answers 401, not 413.
func TestEventsRefuseAnUnsignedRequestBeforeReadingIt(t *testing.T) {
	a := newAPI(t, nil)
	big := `{"pad":"` + strings.Repeat("x", 2<<20) + `"}`
	stale := strconv.FormatInt(a.clock.Now().Add(-10*time.Minute).Unix(), 10)
	for name, hdr := range map[string][]string{
		"no headers":        nil,
		"no signature":      {"X-Slack-Request-Timestamp", strconv.FormatInt(a.clock.Now().Unix(), 10)},
		"a stale timestamp": {"X-Slack-Request-Timestamp", stale, "X-Slack-Signature", "v0=00"},
	} {
		if r := a.call(t, "POST", "/slack/events", "", big, hdr...); r.status != http.StatusUnauthorized {
			t.Errorf("%s with a body of 2 MiB: %d, want 401", name, r.status)
		}
	}
}

// The hop rule of the client address (the review's B2).
func TestClientIPTrustsOnlyTheProxiesHops(t *testing.T) {
	for _, c := range []struct {
		xff  []string
		hops int
		want string
	}{
		{nil, 1, "192.0.2.10"},
		{[]string{"198.51.100.7"}, 1, "198.51.100.7"},
		{[]string{"10.9.9.9, 198.51.100.7"}, 1, "198.51.100.7"},
		{[]string{"10.9.9.9", "198.51.100.7"}, 1, "198.51.100.7"},
		{[]string{"10.9.9.9, 198.51.100.7, 203.0.113.1"}, 2, "198.51.100.7"},
		{[]string{"198.51.100.7"}, 2, "198.51.100.7"},
		{[]string{"10.9.9.9, 198.51.100.7"}, 0, "192.0.2.10"},
		{[]string{" 2001:DB8::1 "}, 1, "2001:db8::1"},
		{[]string{"not-an-ip"}, 1, "not-an-ip"},
		{[]string{" , "}, 1, "192.0.2.10"},
	} {
		r, _ := http.NewRequest("GET", "/", nil)
		r.RemoteAddr = "192.0.2.10:5555"
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := gatewayhttp.ClientIP(r, c.hops); got != c.want {
			t.Errorf("X-Forwarded-For %q, hops %d: %q, want %q", c.xff, c.hops, got, c.want)
		}
	}
	r, _ := http.NewRequest("GET", "/", nil)
	r.RemoteAddr = "no-port"
	if got := gatewayhttp.ClientIP(r, 0); got != "no-port" {
		t.Errorf("a peer address with no port: %q", got)
	}
}

// A cancel with a malformed state spends nothing of the client's limit.
func TestCallbackCancelWithAMalformedStateSpendsNoLimit(t *testing.T) {
	a := newAPI(t, func(c *gatewayhttp.Config) { c.CallbackPerClientPerMinute = 2 })
	for range 5 {
		status, loc := a.noFollow(t, "/slack/oauth/callback?error=access_denied&state=x", "X-Forwarded-For", "198.51.100.20")
		wantHome(t, status, loc, "cancelled", "")
	}
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c&state="+a.startInstall(t), "X-Forwarded-For", "198.51.100.20")
	wantFinish(t, status, loc)
}

// Behind a load balancer that hides client addresses, every caller has
// one address. A flood of guessed states then fills that address's
// bucket, and a real install from the same address must still go
// through: the lookup comes before the limiters (security review N1).
func TestARealCallbackPassesWhenGuessesFilledTheLimits(t *testing.T) {
	a := newAPI(t, nil)
	for i := range 30 {
		a.noFollow(t, "/slack/oauth/callback?code=x&state="+wellFormed(i), "X-Forwarded-For", "10.10.0.1")
	}
	if _, loc := a.noFollow(t, "/slack/oauth/callback?code=x&state="+wellFormed(99), "X-Forwarded-For", "10.10.0.1"); loc.Query().Get("code") != "rate_limited" {
		t.Fatalf("guesses are not limited: %v", loc)
	}
	a.oauth.Grants["c1"] = core.OAuthGrant{TeamID: "TA", TeamName: "Acme", BotUserID: "UA", BotToken: "xoxb-oauth-a"}
	state := a.startInstall(t)
	status, loc := a.noFollow(t, "/slack/oauth/callback?code=c1&state="+state, "X-Forwarded-For", "10.10.0.1")
	wantFinish(t, status, loc)
}
