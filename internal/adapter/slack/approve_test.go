package slack

import (
	"context"
	"encoding/json"
	"errors"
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
	m := core.OutMessage{Channel: "C1", Username: "coder-two", Context: "question", Markdown: "May I merge?", Fallback: "May I merge?", Buttons: ulid1}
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
