package fakeslack

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func TestAuthorizeRedirectsToTheCallbackWithACodeAndTheState(t *testing.T) {
	hub := NewHub("http://hub.example")
	hub.Workspace("acme").SetOAuthApp("1.2", "s3cret")
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()

	q := url.Values{"client_id": {"1.2"}, "redirect_uri": {"http://gw.example/slack/oauth/callback"}, "state": {"st4te"}, "scope": {"channels:read"}}
	resp, err := noRedirect().Get(srv.URL + "/t/acme/oauth/v2/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 302 || loc.Host != "gw.example" || loc.Path != "/slack/oauth/callback" || loc.Query().Get("state") != "st4te" || !strings.HasPrefix(loc.Query().Get("code"), "code-acme-") {
		t.Fatalf("authorize: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// the code buys the bot token of the workspace, once; the Hub finds the workspace by the code
	exchange := func(code, secret string) map[string]any {
		form := url.Values{"code": {code}, "redirect_uri": {"http://gw.example/slack/oauth/callback"}}
		req, _ := http.NewRequest("POST", srv.URL+"/api/oauth.v2.access", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth("1.2", secret)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return out
	}
	code := loc.Query().Get("code")
	if got := exchange(code, "wrong"); got["ok"] != false || got["error"] != "invalid_client_id" {
		t.Fatalf("a wrong secret: %v", got)
	}
	got := exchange(code, "s3cret")
	team, _ := got["team"].(map[string]any)
	if got["ok"] != true || got["token_type"] != "bot" || !strings.HasPrefix(got["access_token"].(string), "xoxb-acme-") || team["id"] != "T0ACME" || got["bot_user_id"] != "U0BOT" {
		t.Fatalf("oauth.v2.access = %v", got)
	}
	if again := exchange(code, "s3cret"); again["ok"] != false || again["error"] != "invalid_code" {
		t.Fatalf("a code works twice: %v", again)
	}
	if bad := exchange("code-nobody-1", "s3cret"); bad["ok"] != false {
		t.Fatalf("a code of no workspace: %v", bad)
	}
	// the token it gave works against the Web API of that workspace
	req, _ := http.NewRequest("POST", srv.URL+"/api/auth.test", nil)
	req.Header.Set("Authorization", "Bearer "+got["access_token"].(string))
	r, _ := http.DefaultClient.Do(req)
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if !strings.Contains(string(b), `"team_id":"T0ACME"`) {
		t.Fatalf("auth.test with the new token: %s", b)
	}
}

func TestAuthorizeRefusesAWrongClientAndCanDeny(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetOAuthApp("1.2", "s3cret")
	get := func(q url.Values) *http.Response {
		r, err := noRedirect().Get(s.srv.URL + "/oauth/v2/authorize?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r
	}
	if r := get(url.Values{"client_id": {"9.9"}, "redirect_uri": {"http://x/cb"}, "state": {"s"}}); r.StatusCode != 400 {
		t.Fatalf("a wrong client id: %d", r.StatusCode)
	}
	if r := get(url.Values{"client_id": {"1.2"}, "state": {"s"}}); r.StatusCode != 400 {
		t.Fatalf("no redirect_uri: %d", r.StatusCode)
	}
	resp, _ := http.Post(s.srv.URL+"/control/oauth-deny", "application/json", nil)
	resp.Body.Close()
	r := get(url.Values{"client_id": {"1.2"}, "redirect_uri": {"http://x/cb"}, "state": {"s"}})
	loc, _ := url.Parse(r.Header.Get("Location"))
	if r.StatusCode != 302 || loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "s" || loc.Query().Get("code") != "" {
		t.Fatalf("a denied install: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	r = get(url.Values{"client_id": {"1.2"}, "redirect_uri": {"http://x/cb"}, "state": {"s"}})
	if loc, _ := url.Parse(r.Header.Get("Location")); loc.Query().Get("code") == "" {
		t.Fatalf("the denial lasted for a second request: %s", r.Header.Get("Location"))
	}
}

func TestConversationsJoinMakesTheBotAMember(t *testing.T) {
	s := New()
	defer s.Close()
	s.AddChannel(Channel{ID: "C1", Name: "out"})
	s.AddChannel(Channel{ID: "G1", Name: "secret", Private: true})
	call := func(ch string) map[string]any {
		req, _ := http.NewRequest("POST", s.srv.URL+"/api/conversations.join", strings.NewReader(url.Values{"channel": {ch}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "Bearer xoxb-test")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return out
	}
	if got := call("C1"); got["ok"] != true {
		t.Fatalf("join: %v", got)
	}
	if !s.channels["C1"].Member {
		t.Fatal("the bot is not a member after the join")
	}
	if got := call("G1"); got["ok"] != false || got["error"] != "method_not_supported_for_channel_type" {
		t.Fatalf("join of a private channel: %v", got)
	}
	if got := call("CNO"); got["ok"] != false || got["error"] != "channel_not_found" {
		t.Fatalf("join of no channel: %v", got)
	}
}

// the gateway's side, as a test double
type gwDouble struct {
	mu     sync.Mutex
	status int
	got    []http.Header
	bodies []string
}

func (g *gwDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	g.mu.Lock()
	g.got, g.bodies = append(g.got, r.Header.Clone()), append(g.bodies, string(b))
	st := g.status
	g.mu.Unlock()
	w.WriteHeader(st)
}

func TestControlEventSignsAndPostsToTheGateway(t *testing.T) {
	gw := &gwDouble{status: 200}
	gws := httptest.NewServer(gw)
	defer gws.Close()
	s := New()
	defer s.Close()
	s.AddChannel(Channel{ID: "C1", Name: "support", Member: true})
	m := s.Say("C1", "U1", "hello", "")
	s.SetEvents(gws.URL+"/slack/events", "whsec")

	post := func(body map[string]any) map[string]any {
		b, _ := json.Marshal(body)
		r, err := http.Post(s.srv.URL+"/control/event", "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return out
	}
	sign := func(secret, ts, body string) string {
		h := hmac.New(sha256.New, []byte(secret))
		h.Write([]byte("v0:" + ts + ":" + body))
		return "v0=" + hex.EncodeToString(h.Sum(nil))
	}
	if out := post(map[string]any{"kind": "message", "channel": "C1", "ts": m.TS, "event_id": "Ev1"}); out["status"] != float64(200) {
		t.Fatalf("event: %v", out)
	}
	gw.mu.Lock()
	h, body := gw.got[0], gw.bodies[0]
	gw.mu.Unlock()
	ts := h.Get("X-Slack-Request-Timestamp")
	if h.Get("X-Slack-Signature") != sign("whsec", ts, body) {
		t.Fatalf("the signature is not Slack's: %q", h.Get("X-Slack-Signature"))
	}
	if n, _ := strconv.ParseInt(ts, 10, 64); time.Since(time.Unix(n, 0)) > time.Minute {
		t.Fatalf("the timestamp %s is old", ts)
	}
	var ev struct {
		Type    string         `json:"type"`
		TeamID  string         `json:"team_id"`
		EventID string         `json:"event_id"`
		Event   map[string]any `json:"event"`
	}
	if err := json.Unmarshal([]byte(body), &ev); err != nil || ev.Type != "event_callback" || ev.TeamID != "T0FAKE" || ev.EventID != "Ev1" || ev.Event["text"] != "hello" || ev.Event["channel"] != "C1" || ev.Event["ts"] != m.TS {
		t.Fatalf("the body = %s (%v)", body, err)
	}
	// forged, stale, none
	post(map[string]any{"kind": "message", "channel": "C1", "ts": m.TS, "event_id": "Ev2", "signature": "forged"})
	post(map[string]any{"kind": "message", "channel": "C1", "ts": m.TS, "event_id": "Ev3", "signature": "stale"})
	post(map[string]any{"kind": "message", "channel": "C1", "ts": m.TS, "event_id": "Ev4", "signature": "none"})
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if len(gw.got) != 4 {
		t.Fatalf("the gateway got %d requests", len(gw.got))
	}
	if gw.got[1].Get("X-Slack-Signature") == sign("whsec", gw.got[1].Get("X-Slack-Request-Timestamp"), gw.bodies[1]) {
		t.Fatal("a forged signature is valid")
	}
	if ts, _ := strconv.ParseInt(gw.got[2].Get("X-Slack-Request-Timestamp"), 10, 64); time.Since(time.Unix(ts, 0)) < 9*time.Minute || gw.got[2].Get("X-Slack-Signature") != sign("whsec", gw.got[2].Get("X-Slack-Request-Timestamp"), gw.bodies[2]) {
		t.Fatal("a stale event must be signed right, with an old timestamp")
	}
	if gw.got[3].Get("X-Slack-Signature") != "" {
		t.Fatal("signature none sent a signature")
	}
}

func TestControlEventKindsAndErrors(t *testing.T) {
	gw := &gwDouble{status: 401}
	gws := httptest.NewServer(gw)
	defer gws.Close()
	s := New()
	defer s.Close()
	post := func(body string) (int, map[string]any) {
		r, err := http.Post(s.srv.URL+"/control/event", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	if code, _ := post(`{"kind":"app_uninstalled"}`); code != 409 {
		t.Fatalf("an event with no target: %d", code)
	}
	s.SetEvents(gws.URL, "k")
	if code, out := post(`{"kind":"app_uninstalled","event_id":"EvU"}`); code != 200 || out["status"] != float64(401) {
		t.Fatalf("a refused event: %d %v", code, out)
	}
	post(`{"kind":"tokens_revoked"}`)
	post(`{"kind":"url_verification","challenge":"c-1"}`)
	gw.mu.Lock()
	defer gw.mu.Unlock()
	if !strings.Contains(gw.bodies[0], `"type":"app_uninstalled"`) || !strings.Contains(gw.bodies[1], `"type":"tokens_revoked"`) || !strings.Contains(gw.bodies[2], `"challenge":"c-1"`) {
		t.Fatalf("bodies: %v", gw.bodies)
	}
	if code, _ := post(`{"kind":"message","channel":"C9","ts":"1.1"}`); code != 404 {
		t.Fatalf("an event of a message that is not there: %d", code)
	}
	if code, _ := post(`{"kind":"nope"}`); code != 400 {
		t.Fatalf("an unknown kind: %d", code)
	}
	if code, _ := post(`not json`); code != 400 {
		t.Fatalf("not json: %d", code)
	}
}

// auth.revoke ends the bot token, and the stats count oauth.v2.access, so
// that a test can see that the gateway did not exchange a code.
func TestAuthRevokeAndTheExchangeCount(t *testing.T) {
	hub := NewHub("http://hub.example")
	hub.Workspace("acme").SetOAuthApp("1.2", "s3cret")
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	call := func(method, token string, form url.Values) map[string]any {
		req, _ := http.NewRequest("POST", srv.URL+"/api/"+method, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			req.SetBasicAuth("1.2", "s3cret")
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return out
	}
	_ = call("oauth.v2.access", "", url.Values{"code": {"code-acme-99"}})
	if n := hub.Workspace("acme").Calls()["oauth.v2.access"]; n != 1 {
		t.Fatalf("oauth.v2.access was counted %d times, want 1", n)
	}
	token := "xoxb-acme-oauth"
	if got := call("auth.revoke", token, nil); got["ok"] != true || got["revoked"] != true {
		t.Fatalf("auth.revoke: %v", got)
	}
	if got := call("auth.test", token, nil); got["ok"] != false || got["error"] != "token_revoked" {
		t.Fatalf("auth.test after the revoke: %v", got)
	}
	if got := call("auth.revoke", token, nil); got["ok"] != false || got["error"] != "token_revoked" {
		t.Fatalf("a second auth.revoke: %v", got)
	}
}
