package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

const sess1 = "25fde3bf-8c08-4b6a-957b-23feaf07ee33"

func TestTheFormOfAsk(t *testing.T) {
	fs, _ := newWorld(t)
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	now := time.Now()
	long := strings.Repeat("h", 64) // the longest handle, two times: the label has the short id too
	f := core.AskForm{Channel: "C1", Session: sess1, Text: "what is up?", Now: now, Agents: []core.Agent{
		{Handle: "coder-two", Session: sess1, LastActive: now.Add(-5 * time.Minute)},
		{Handle: long, Session: "11111111-aaaa-4aaa-8aaa-000000000001", LastActive: now}, {Handle: long, Session: "22222222-aaaa-4aaa-8aaa-000000000001", LastActive: now},
	}}
	if err := k.OpenAsk(bg, "xoxb-1", fs.Trigger("U1"), f); err != nil {
		t.Fatal(err)
	}
	open, ok := fs.FormOf("U1")
	if !ok || open.View.Metadata != "C1" || len(open.View.Blocks) != 2 {
		t.Fatalf("%+v", open)
	}
	pick, text := open.View.Blocks[0].Element, open.View.Blocks[1].Element
	if len(pick.Options) != 3 || pick.Initial == nil || pick.Initial.Value != sess1 || pick.Options[0].Description.Text != "Active 5 minutes ago" ||
		pick.Options[1].Text.Text != long+" #11111111" || text.Value != "what is up?" || text.Max != core.MaxAskText {
		t.Fatalf("%+v", open.View)
	}

	// what the person sends reads back
	payload, err := open.Submission("T1", "coder-two", "hello")
	if err != nil {
		t.Fatal(err)
	}
	a, ok := k.ReadAsk(payload)
	if !ok || a.ID != open.ID || a.Team != "T1" || a.Channel != "C1" || a.User != "U1" || a.Session != sess1 || a.Text != "hello" {
		t.Fatalf("%+v, %v", a, ok)
	}
	for _, other := range []string{``, `{"type":"block_actions","view":{"callback_id":"statefs_ask"}}`, `{"type":"view_submission","view":{"callback_id":"other"}}`} {
		if _, ok := k.ReadAsk([]byte(other)); ok {
			t.Fatalf("%q is a question", other)
		}
	}

	// nothing is picked, and more agents than Slack shows
	f.Session, f.Text, f.Agents = "", "", nil
	for i := range 150 {
		f.Agents = append(f.Agents, core.Agent{Handle: fmt.Sprintf("a%d", i), Session: fmt.Sprintf("%08d-aaaa-4aaa-8aaa-000000000001", i), LastActive: now})
	}
	if err := k.OpenAsk(bg, "xoxb-1", fs.Trigger("U2"), f); err != nil {
		t.Fatal(err)
	}
	if open, _ := fs.FormOf("U2"); len(open.View.Blocks[0].Element.Options) != core.MaxAskAgents || open.View.Blocks[0].Element.Initial != nil {
		t.Fatalf("%d options", len(open.View.Blocks[0].Element.Options))
	}

	if err := k.OpenAsk(bg, "xoxb-1", "old", f); err == nil {
		t.Fatal("a trigger that Slack does not know opened a form")
	}
	fs.RevokeBot()
	if err := k.OpenAsk(bg, "xoxb-1", fs.Trigger("U1"), f); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("with a revoked token = %v", err)
	}
}

func askRow(t *testing.T, id, team string, at time.Time) core.InboxEvent {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "statefs_ask", "ask": core.Ask{ID: id, Team: team, Channel: "C1", User: "U1", Session: sess1, Text: "q", At: at}})
	if err != nil {
		t.Fatal(err)
	}
	return core.InboxEvent{EventID: "ask:" + id, Tenant: "t1", Team: team, Payload: b, ReceivedAt: at}
}

// A question that fails keeps its row, and does not hold back the messages
// behind it.
func TestInboxKeepsAQuestionUntilItIsDone(t *testing.T) {
	_, c := newWorld(t)
	if _, err := c.Team(bg); err != nil {
		t.Fatal(err)
	}
	inbox, s := core.NewFakeInbox(), &sink{}
	_, _ = inbox.Add(bg, askRow(t, "V1", "T1", time.Now()))
	_, _ = inbox.Add(bg, core.InboxEvent{EventID: "m", Tenant: "t1", Team: "T1", Payload: []byte(payloads["a message"]), ReceivedAt: time.Now()})
	var tries atomic.Int32
	link := "" // read after the listener ended
	ask := func(_ context.Context, a core.Ask) error {
		link = a.Permalink("1700000000.000100")
		switch tries.Add(1) {
		case 1:
			return errors.New("down")
		case 2:
			if len(s.all()) != 1 {
				t.Error("the message waited for the question")
			}
			return core.ErrNotRunning
		}
		return nil
	}
	// a new row wakes the listener before askRetry is over
	done := func() bool {
		_, _ = inbox.Add(bg, askRow(t, fmt.Sprint("other", time.Now().UnixNano()), "T2", time.Now()))
		return tries.Load() >= 3 && inbox.Len() <= 1
	}
	runInbox(t, c, inbox, s, func(cfg *InboxConfig) { cfg.Ask = ask }, done)
	if !strings.Contains(link, "/archives/C1/p1700000000000100") {
		t.Fatalf("the permalink is %q", link)
	}
}

func TestInboxDropsAQuestionThatNobodyCarries(t *testing.T) {
	_, c := newWorld(t)
	for name, e := range map[string]core.InboxEvent{"another workspace": askRow(t, "V1", "T2", time.Now()), "old": askRow(t, "V2", "T1", time.Now().Add(-25*time.Hour))} {
		inbox, s := core.NewFakeInbox(), &sink{}
		_, _ = inbox.Add(bg, e)
		runInbox(t, c, inbox, s, func(cfg *InboxConfig) {
			cfg.Ask = func(context.Context, core.Ask) error { t.Errorf("%s: the question was carried", name); return nil }
		}, func() bool { return inbox.Len() == 0 })
	}
	inbox, s := core.NewFakeInbox(), &sink{}
	_, _ = inbox.Add(bg, askRow(t, "V3", "T1", time.Now()))
	runInbox(t, c, inbox, s, func(*InboxConfig) {}, func() bool { return inbox.Len() == 0 })
	if len(s.all()) != 0 {
		t.Fatalf("a question became a message: %+v", s.all())
	}
}
