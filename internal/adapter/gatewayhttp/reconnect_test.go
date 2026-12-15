package gatewayhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/core"
)

const reconnectBody = `{"enroll_url":"https://d/enroll#good-2"}`

func (a *api) setState(t *testing.T, tenant, state, reason string) {
	t.Helper()
	o, err := a.orgs.Get(context.Background(), tenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.orgs.SetStateIf(context.Background(), tenant, o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, state, reason); err != nil {
		t.Fatal(err)
	}
}

func TestStateOfAPausedAndOfARemovedBridge(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")

	a.setState(t, "ta", core.OrgPaused, core.ReasonSponsorInactive)
	m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t)
	if m["connected"] != true || m["state"] != "paused" || m["reason"] != "sponsor_inactive" || m["sponsor"] != "dana" {
		t.Fatalf("paused: %v", m)
	}

	a.setState(t, "ta", core.OrgDisconnected, core.ReasonBridgeRemoved)
	m = a.call(t, "GET", "/v1/slack", "admin-a", "").json(t)
	if m["connected"] != false || m["state"] != "disconnected" || m["reason"] != "bridge_removed" {
		t.Fatalf("bridge removed: %v", m)
	}

	// With no name on the record, the page says it in words.
	a.setState(t, "ta", core.OrgPaused, core.ReasonSponsorInactive)
	o, _ := a.orgs.Get(context.Background(), "ta")
	o.CreatedBy = ""
	_ = a.orgs.Put(context.Background(), o)
	if m := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t); m["sponsor"] != "the admin who connected Slack" {
		t.Fatalf("a record with no admin name: %v", m)
	}
}

func TestReconnect(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	if r := a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","channel":"C1"}`); r.status != 200 {
		t.Fatalf("link: %d %s", r.status, r.body)
	}
	before, _ := a.orgs.Get(context.Background(), "ta")
	a.setState(t, "ta", core.OrgPaused, core.ReasonSponsorInactive)

	r := a.call(t, "POST", "/v1/slack/reconnect", "admin-a2", reconnectBody)
	m := r.json(t)
	if r.status != 200 || m["connected"] != true || m["state"] != "connected" || m["old_key_revoked"] != true || m["team_name"] != "Acme" {
		t.Fatalf("reconnect: %d %s", r.status, r.body)
	}
	after, _ := a.orgs.Get(context.Background(), "ta")
	if after.State != core.OrgConnected || after.Reason != "" || after.CreatedBy != "fay" || string(after.SealedIdentity) == "" {
		t.Fatalf("the record: %+v", after)
	}
	bot, _ := a.sealer.Open(after.Tenant, core.FieldBotToken, after.SealedBotToken)
	oldBot, _ := a.sealer.Open(before.Tenant, core.FieldBotToken, before.SealedBotToken)
	if string(bot) != string(oldBot) || string(bot) != "xoxb-a" {
		t.Fatalf("the bot token changed: %q", bot)
	}
	st := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t)
	if st["state"] != "connected" || len(st["links"].([]any)) != 1 || st["reason"] != nil {
		t.Fatalf("state after reconnect: %v", st)
	}
	if len(a.revoker.Revoked) != 1 {
		t.Fatalf("revoked %d keys, want 1", len(a.revoker.Revoked))
	}

	// The old key stays when the directory will not revoke it, and the
	// answer says so.
	a.revoker.Err = errors.New("no")
	a.setState(t, "ta", core.OrgDisconnected, core.ReasonBridgeRemoved)
	m = a.call(t, "POST", "/v1/slack/reconnect", "admin-a", `{"enroll_url":"https://d/enroll#good-3","username":"slack-gateway-acme"}`).json(t)
	if m["connected"] != true || m["old_key_revoked"] != false {
		t.Fatalf("reconnect with a key that stays: %v", m)
	}
}

func TestReconnectIsRefused(t *testing.T) {
	a := newAPI(t, nil)
	// Never connected.
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-a", reconnectBody), 409, "not_connected")
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	before, _ := a.orgs.Get(context.Background(), "ta")

	// Not an admin; no token.
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "member-a", reconnectBody), 403, "forbidden")
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "", reconnectBody), 401, "unauthorized")
	// Another organization: its admin names this tenant, or has no connection of its own.
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect?tenant=ta", "admin-b", reconnectBody), 403, "forbidden")
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-b", `{"enroll_url":"https://d/enroll#good-globex"}`), 409, "not_connected")

	// The calls that fail for their own reasons.
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-a", `{"enroll_url":"https://d/enroll#spent"}`), 400, "enroll_failed")
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-a", `{}`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-a", `not json`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-a", `{"enroll_url":"https://d/enroll#good","username":"nobody"}`), 400, "bad_request")
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-a", `{"enroll_url":"https://d/enroll#good-globex"}`), 400, "bridge_member")
	a.check["ta"].Bot = "xoxb-rotated"
	r := a.call(t, "POST", "/v1/slack/reconnect", "admin-a", reconnectBody)
	wantError(t, r, 409, "token_invalid")
	if !strings.Contains(string(r.body), "connect again") {
		t.Fatalf("the words: %s", r.body)
	}
	a.check["ta"].Bot = "xoxb-a"
	a.check["ta"].SocketOff = true
	wantError(t, a.call(t, "POST", "/v1/slack/reconnect", "admin-a", reconnectBody), 409, "socket_mode_off")
	a.check["ta"].SocketOff = false
	a.orgs.Err = errors.New("db down")
	if r := a.call(t, "POST", "/v1/slack/reconnect", "admin-a", reconnectBody); r.status != 500 {
		t.Fatalf("store down: %d %s", r.status, r.body)
	}
	a.orgs.Err = nil

	after, _ := a.orgs.Get(context.Background(), "ta")
	if string(after.SealedIdentity) != string(before.SealedIdentity) || after.CreatedBy != "dana" || len(a.revoker.Revoked) != 0 {
		t.Fatalf("a refused reconnect changed the record: %+v", after)
	}
}

func TestPluginDescribesReconnectAndTheStateWords(t *testing.T) {
	a := newAPI(t, nil)
	var p gatewayhttp.Plugin
	if err := json.Unmarshal(a.call(t, "GET", "/v1/plugin", "", "").body, &p); err != nil {
		t.Fatal(err)
	}
	if p.Reconnect.Name != "reconnect" || p.Reconnect.Method != "POST" || p.Reconnect.Path != "/v1/slack/reconnect" ||
		strings.Join(p.Reconnect.Body, ",") != "enroll_url,username" || p.Reconnect.Label != "Reconnect" || p.Reconnect.Help == "" {
		t.Fatalf("reconnect: %+v", p.Reconnect)
	}
	if got := a.call(t, p.Reconnect.Method, p.Reconnect.Path, "", ""); got.status != 401 {
		t.Fatalf("the reconnect route answered %d with no token", got.status)
	}
	want := "Slack is paused: {sponsor} has not signed in to statefs for 7 days. Ask them to sign in, or click Reconnect to take it over."
	if p.States["paused"].Text != want || p.Reasons["sponsor_inactive"] != want {
		t.Fatalf("paused: %+v / %q", p.States["paused"], p.Reasons["sponsor_inactive"])
	}
	if p.State.Subject != "team_name" {
		t.Fatalf("state.subject = %q", p.State.Subject)
	}
	tones := map[string]string{"connected": "ok", "paused": "warn", "disconnected": "error", "pending": "info"}
	for state, tone := range tones {
		if w := p.States[state]; w.Label == "" || w.Text == "" || w.Tone != tone {
			t.Errorf("state %q: %+v, want tone %s", state, w, tone)
		}
	}
	for _, r := range []string{"not_member", "private", "channel_taken", "channel_not_found", "no_access", "not_found", "sponsor_inactive", "bridge_removed"} {
		if p.Reasons[r] == "" {
			t.Errorf("no words for reason %q", r)
		}
	}
	if !strings.Contains(p.Reasons["not_member"], "#{channel_name}") || !strings.Contains(p.Reasons["private"], "#{channel_name}") {
		t.Errorf("the channel words: %q %q", p.Reasons["not_member"], p.Reasons["private"])
	}
	for _, c := range []string{"token_invalid", "socket_mode_off", "team_taken", "enroll_failed", "bridge_member", "bad_request", "too_many_links", "identity_exists"} {
		if p.Errors[c] == "" {
			t.Errorf("no words for error %q", c)
		}
	}
	// The way to the member is the same as connect's.
	if !strings.Contains(p.Reconnect.Help, "create_only") {
		t.Fatalf("reconnect help: %q", p.Reconnect.Help)
	}
}
