package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

const ulid1 = "01J6AAAAAAAAAAAAAAAAAAAA30"

func TestTheButtonsOfAnApproval(t *testing.T) {
	fs, c := newWorld(t)
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	m := core.OutMessage{Channel: "C1", Username: "coder-two", Context: "question", Markdown: "May I merge?", Fallback: "May I merge?", Buttons: ulid1, Shown: "0a1b2c3d4e5f6071"}
	ts, err := c.Post(bg, m)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for label, want := range map[string]string{"Approve": core.DecisionApproved, "Refuse": core.DecisionRefused} {
		payload, err := fs.Click("C1", ts, "U1", label)
		if err != nil {
			t.Fatal(err)
		}
		d, ok := k.ReadDecision(payload)
		if !ok || d.Decided != want || d.Question != ulid1 || d.Team != "T0FAKE" || d.Channel != "C1" || d.TS != ts || d.User != "U1" || d.ID == "" || ids[d.ID] {
			t.Fatalf("%s: %+v, %v", label, d, ok)
		}
		if (d.Shown == m.Shown) != (label == "Approve") {
			t.Fatalf("%s has the mark %q", label, d.Shown)
		}
		ids[d.ID] = true
		if _, ok := k.ReadAsk(payload); ok {
			t.Fatal("a click is a question")
		}
		for old, other := range map[string]string{`"block_actions"`: `"shortcut"`, `"statefs_decision"`: `"other"`, `"action_id":"` + strings.ToLower(label): `"action_id":"deploy`, `"action_ts":"`: `"no_ts":"`} {
			changed := strings.Replace(string(payload), old, other, 1)
			if changed == string(payload) {
				t.Fatalf("the payload has no %s: %s", old, payload)
			}
			if _, ok := k.ReadDecision([]byte(changed)); ok {
				t.Fatalf("%s is a click", changed)
			}
		}
	}

	m.Buttons, m.Decision = "", "Approved by <@U1> (dana)"
	if err := c.Update(bg, ts, m); err != nil {
		t.Fatal(err)
	}
	posted := fs.Posted()
	after, _ := json.Marshal(posted[len(posted)-1].Blocks)
	if len(posted) != 1 || !strings.Contains(string(after), "Approved by") || !strings.Contains(string(after), "May I merge?") || strings.Contains(string(after), `"actions"`) {
		t.Fatalf("%d messages, %s", len(posted), after)
	}
	if err := c.Update(bg, "1.1", m); err == nil {
		t.Fatal("a message that is not there was updated")
	}
}

func decisionRow(t *testing.T, id, team string, at time.Time) core.InboxEvent {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "statefs_decision", "decision": core.Decision{ID: id, Team: team, Channel: "C1", TS: "1.1", User: "U1", Question: ulid1, Decided: core.DecisionApproved, At: at}})
	if err != nil {
		t.Fatal(err)
	}
	return core.InboxEvent{EventID: "decide:" + id, Tenant: "t1", Team: team, Payload: b, ReceivedAt: at}
}

func TestInboxCarriesAClick(t *testing.T) {
	_, c := newWorld(t)
	inbox, s := core.NewFakeInbox(), &sink{}
	_, _ = inbox.Add(bg, decisionRow(t, "D1", "T1", time.Now()))
	_, _ = inbox.Add(bg, decisionRow(t, "D2", "T2", time.Now()))                    // another workspace
	_, _ = inbox.Add(bg, decisionRow(t, "D3", "T1", time.Now().Add(-25*time.Hour))) // old
	var tries atomic.Int32
	decide := func(_ context.Context, d core.Decision) error {
		if d.ID != "D1" || d.Question != ulid1 || d.Decided != core.DecisionApproved {
			t.Errorf("%+v", d)
		}
		if tries.Add(1) == 1 {
			return errors.New("down")
		}
		return nil
	}
	runInbox(t, c, inbox, s, func(cfg *InboxConfig) { cfg.Decide = decide }, func() bool { return inbox.Len() == 0 })
	if tries.Load() != 2 || len(s.all()) != 0 {
		t.Fatalf("%d tries, messages %+v", tries.Load(), s.all())
	}
	// where nothing carries a click, its row goes
	_, _ = inbox.Add(bg, decisionRow(t, "D4", "T1", time.Now()))
	runInbox(t, c, inbox, s, func(*InboxConfig) {}, func() bool { return inbox.Len() == 0 })
	if len(s.all()) != 0 {
		t.Fatalf("a click became a message: %+v", s.all())
	}
}

var update = flag.Bool("update", false, "write the files of testdata again")

// golden compares v with testdata/name. The files are the messages and the
// form as Slack gets them: paste one in Slack's Block Kit Builder to see it.
func golden(t *testing.T, name string, v any) {
	t.Helper()
	b := &bytes.Buffer{}
	e := json.NewEncoder(b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) //nolint:gosec // a file of this test
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b.Bytes(), want) {
		t.Errorf("%s changed. If it is right, run the test with -update:\n%s", path, b)
	}
}

// Each state of a question that asks for an action, as Slack gets it.
func TestTheBlocksOfAnAction(t *testing.T) {
	const head = "543b7a1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f50"
	question := func(needs string, action map[string]any) core.OutMessage {
		p := core.Post{
			EventID: ulid1, Kind: "post.ask_" + needs, Role: "assistant", Participant: "coder-two", Text: "All checks passed. May I go on?",
			Session: "25fde3bf-8c08-4b6a-957b-23feaf07ee33",
		}
		if action != nil {
			p.Content = map[string]any{"action": action}
		}
		m, ok := core.Render(p, core.Link{Channel: "C1"}, nil, core.MarkdownBlockBytes)
		if !ok {
			t.Fatal("not rendered")
		}
		return m
	}
	merge := func() core.OutMessage {
		return question("merge", map[string]any{"kind": "merge", "repo": "quantumwake/statefs", "pr": float64(31), "head": head})
	}
	decided := func(line, revoke string) core.OutMessage {
		m := merge()
		m.Buttons, m.Decision, m.Revoke = "", line, revoke
		return m
	}
	for name, c := range map[string]struct {
		m       core.OutMessage
		buttons []string
	}{
		"merge":     {merge(), []string{"Approve", "Refuse"}},
		"release":   {question("release", map[string]any{"kind": "release", "repo": "quantumwake/statefs", "tag": "v0.7.3", "head": head}), []string{"Approve", "Refuse"}},
		"delete":    {question("delete", map[string]any{"kind": "delete", "target": "namespace orders"}), []string{"Approve", "Refuse"}},
		"no_action": {question("merge", nil), []string{"Refuse"}},
		"approved":  {decided("Approved by <@U1> (dana)", ulid1), []string{"Revoke"}},
		"ended":     {decided("Approved by <@U1> (dana)", ""), nil},
		"refused":   {decided("Refused by <@U1> (dana): The tests of the gate are missing.", ""), nil},
		"revoked":   {decided("Approved by <@U1> (dana)\nRevoked by <@U2> (sam) <!date^1797649800^{date_short_pretty} at {time}|2026-12-19 03:10 UTC>", ""), nil},
	} {
		t.Run(name, func(t *testing.T) {
			fs, client := newWorld(t)
			ts, err := client.Post(bg, c.m)
			if err != nil {
				t.Fatal(err)
			}
			posted := fs.Posted()
			golden(t, "action_"+name+".json", map[string]any{"blocks": posted[len(posted)-1].Blocks})
			for _, label := range []string{"Approve", "Refuse", "Revoke"} {
				if _, err := fs.Click("C1", ts, "U1", label); (err == nil) != slices.Contains(c.buttons, label) {
					t.Errorf("the button %s: %v", label, err)
				}
			}
		})
	}
}

func TestAClickOnRevoke(t *testing.T) {
	fs, c := newWorld(t)
	ts, err := c.Post(bg, core.OutMessage{Channel: "C1", Username: "coder-two", Markdown: "x", Fallback: "x", Revoke: ulid1})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fs.Click("C1", ts, "U1", "Revoke")
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := NewChecker(CheckerConfig{APIURL: fs.URL}).ReadDecision(payload); !ok || d.Decided != core.DecisionRevoked || d.Question != ulid1 || d.TS != ts {
		t.Fatalf("%+v, %v", d, ok)
	}
}

func TestTheFormOfRefuse(t *testing.T) {
	fs, c := newWorld(t)
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	ts, err := c.Post(bg, core.OutMessage{Channel: "C1", Username: "coder-two", Markdown: "x", Fallback: "x", Buttons: ulid1})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fs.Click("C1", ts, "U1", "Refuse")
	if err != nil {
		t.Fatal(err)
	}
	d, ok := k.ReadDecision(payload)
	if !ok || d.Trigger == "" {
		t.Fatalf("%+v, %v", d, ok)
	}
	if b, err := json.Marshal(d); err != nil || strings.Contains(string(b), d.Trigger) {
		t.Fatalf("the trigger is stored: %s, %v", b, err)
	}
	if err := k.OpenRefuse(bg, "xoxb-test", d); err != nil {
		t.Fatal(err)
	}
	if err := k.OpenRefuse(bg, "xoxb-test", d); err == nil {
		t.Fatal("a trigger worked two times")
	}
	form, ok := fs.FormOf("U1")
	if !ok {
		t.Fatal("no form")
	}
	golden(t, "refuse_form.json", json.RawMessage(strings.Replace(string(form.Raw), ts, "1700000000.000100", 1)))

	for _, reason := range []string{"", "The tests are missing."} {
		sent, err := form.Submission("T0FAKE", "", reason)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := k.ReadRefusal(sent)
		if !ok || got.Decided != core.DecisionRefused || got.Reason != reason || got.Question != ulid1 || got.TS != ts || got.Channel != "C1" || got.Team != "T0FAKE" || got.User != "U1" || got.ID != "T0FAKE/refuse/"+form.ID {
			t.Fatalf("%+v, %v", got, ok)
		}
		if _, ok := k.ReadAsk(sent); ok {
			t.Fatal("a refusal is a question to an agent")
		}
		for old, other := range map[string]string{`"view_submission"`: `"view_closed"`, refuseCallback: "other", `"id":"` + form.ID: `"id":"`, `"private_metadata":"{`: `"private_metadata":"`} {
			changed := strings.Replace(string(sent), old, other, 1)
			if changed == string(sent) {
				t.Fatalf("the payload has no %s: %s", old, sent)
			}
			if _, ok := k.ReadRefusal([]byte(changed)); ok {
				t.Fatalf("%s is a refusal", changed)
			}
		}
	}
	if _, ok := k.ReadRefusal(payload); ok {
		t.Fatal("a click is a form")
	}
}
