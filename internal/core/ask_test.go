package core_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// A person who starts a thread with an agent's name goes on in the thread
// without the name.
func TestAThreadThatAPersonStartedWithAnAgentGoesToThatAgent(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA11", "tester", sessR)
	root := r.slack.Say("C1", "U1", "@coder-two hello")
	first := r.carry(t, root)
	if first.To != sessP {
		t.Fatalf("%+v", first)
	}
	p := r.carry(t, r.slack.Reply("C1", root.TS, "U1", "and one more thing"))
	if p.To != sessP || p.ReplyTo != first.EventID || slackInfo(p)["address"] != core.AddressThread {
		t.Fatalf("the reply: %+v", p)
	}
	// a name still wins
	if p := r.carry(t, r.slack.Reply("C1", root.TS, "U1", "@tester what do you think?")); p.To != sessR {
		t.Fatalf("a name in the thread: %+v", p)
	}
	// and the journal holds it
	state, err := core.LoadState(bg, r.jr, 0, 0, 0, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	r.state = state
	r.restart(t)
	if p := r.carry(t, r.slack.Reply("C1", root.TS, "U1", "still there?")); p.To != sessP {
		t.Fatalf("after a restart: %+v", p)
	}
	// a person who is not connected wakes nobody there
	r.wantNobody(t, "a stranger in the thread", r.carry(t, r.slack.Reply("C1", root.TS, "U2", "me too")))
	// a thread that names nobody stays a thread of people
	plain := r.slack.Say("C1", "U1", "lunch?")
	r.carry(t, plain)
	r.wantNobody(t, "a thread of people", r.carry(t, r.slack.Reply("C1", plain.TS, "U1", "yes")))
}

func (r *talkRig) question(id, text string) core.Ask {
	return core.Ask{ID: id, Team: "T1", Channel: "C1", User: "U1", Session: sessP, Text: text, At: r.clock.Now(),
		Permalink: func(ts string) string { return "https://acme/" + ts }}
}

func TestAQuestionOfTheFormWakesTheAgent(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	sent, rows := len(r.slack.Sent()), len(r.rows())
	if err := r.in.Ask(bg, r.question("V1", "is 1 < 2 & &lt; a word? <!channel>")); err != nil {
		t.Fatal(err)
	}
	out := r.slack.Sent()
	if len(out) != sent+1 || out[sent].Channel != "C1" || out[sent].ThreadTS != "" || out[sent].Context != "<@U1> asks *coder-two*" ||
		strings.Contains(out[sent].Markdown, "<!channel>") || !strings.Contains(out[sent].Markdown, "1 &lt; 2 &amp; &amp;lt; a word?") {
		t.Fatalf("in Slack: %+v", out[sent:])
	}
	all := r.slack.Messages("C1")
	shown := all[len(all)-1]
	got := r.rows()
	p := got[len(got)-1]
	info := slackInfo(p)
	if len(got) != rows+1 || p.To != sessP || p.ReplyTo != "" || p.Text != "is 1 < 2 & &lt; a word? <!channel>" || p.Kind != "post.comment" || p.Identity != "slack:U1" ||
		p.Participant != "slack:dana-fox" || info["address"] != core.AddressPicker || info["member"] != "dana" || info["ts"] != shown.TS || info["permalink"] != "https://acme/"+shown.TS {
		t.Fatalf("the post: %+v", p)
	}
	r.said(t, "")

	// the same form again is the same question
	if err := r.in.Ask(bg, r.question("V1", "again")); err != nil || len(r.rows()) != rows+1 || len(r.slack.Sent()) != sent+1 {
		t.Fatalf("one form made two questions: %v", err)
	}
	// the bot's message does not come back as a message of a person
	if n, err := r.in.CatchUp(bg, r.link); err != nil || len(r.rows()) != rows+1 {
		t.Fatalf("catch-up = %d, %v, %d rows", n, err, len(r.rows()))
	}
	// the agent answers in the thread, and the person goes on there
	r.post("01J6AAAAAAAAAAAAAAAAAAAA20", "post.answer", "yes", func(q *core.Post) { q.Participant, q.Session, q.ReplyTo = "coder-two", sessP, p.EventID })
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if out := r.slack.Sent(); out[len(out)-1].ThreadTS != shown.TS {
		t.Fatalf("the answer is not in the thread: %+v", out[len(out)-1])
	}
	if p := r.carry(t, r.slack.Reply("C1", shown.TS, "U1", "thanks")); p.To != sessP {
		t.Fatalf("the reply in the thread: %+v", p)
	}
}

// Whatever fails, a question is shown one time and posted one time.
func TestAQuestionIsTriedAgainAndNeverDoubled(t *testing.T) {
	down := errors.New("down")
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	sent, rows := len(r.slack.Sent()), len(r.rows())
	for i, f := range []struct {
		name string
		fail func()
	}{
		{"the store of people", func() { r.people.SetErr(down) }},
		{"the list of agents", func() { r.conv.Fail("Head", down) }},
		{"Slack", func() { r.slack.FailPost(down) }},
		{"the conversation", func() { r.conv.Fail("Append", down) }},
	} {
		q := r.question("V"+f.name, "q")
		f.fail()
		if err := r.in.Ask(bg, q); !errors.Is(err, down) {
			t.Fatalf("%s is down: Ask = %v", f.name, err)
		}
		r.people.SetErr(nil)
		if err := r.in.Ask(bg, q); err != nil {
			t.Fatalf("%s is back: Ask = %v", f.name, err)
		}
		if s, n := len(r.slack.Sent())-sent, len(r.rows())-rows; s != i+1 || n != i+1 {
			t.Fatalf("after %s: %d messages and %d posts, want %d of each", f.name, s, n, i+1)
		}
	}

	// the journal is down: the question is done, and its pair is written later
	r.jr.FailRecord(down)
	q := r.question("Vj", "q")
	if err := r.in.Ask(bg, q); err != nil {
		t.Fatalf("the journal is down: Ask = %v", err)
	}
	if _, err := r.in.Drain(bg, r.link); err != nil {
		t.Fatal(err)
	}
	shown := r.slack.Messages("C1")
	e := r.jr.Entries()
	if last := e[len(e)-1]; last.TS != shown[len(shown)-1].TS || last.Type != core.EntryPair || last.Session != sessP {
		t.Fatalf("the pair was lost: %+v", last)
	}
	r.said(t, "")
}

func TestAQuestionIsRefusedInPrivate(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(t *testing.T, r *talkRig, q *core.Ask)
		want string
	}{
		"not connected": {func(_ *testing.T, _ *talkRig, q *core.Ask) { q.User = "U2" }, "/statefs connect"},
		"Talk is off":   {func(t *testing.T, r *talkRig, _ *core.Ask) { r.talk(t, core.TalkNobody, r.clock.Now()) }, "You cannot talk to agents"},
		"left the organization": {func(_ *testing.T, r *talkRig, _ *core.Ask) {
			r.members.Set(nil, gatewaySeat, person("eve"))
			r.clock.Advance(11 * time.Minute)
		}, "is not in acme any more"},
		"not an agent of this channel": {func(_ *testing.T, _ *talkRig, q *core.Ask) { q.Session = sessR }, "did not post here"},
		"a secret": {func(_ *testing.T, _ *talkRig, q *core.Ask) {
			q.Text = "use xoxb-123456789012-123456789012-abcdefghijklmnopqrstuvwx"
		}, "password or a key"},
		"too late":      {func(_ *testing.T, r *talkRig, _ *core.Ask) { r.clock.Advance(11 * time.Minute) }, "Type `/statefs ask` again"},
		"link is gone":  {func(_ *testing.T, r *talkRig, _ *core.Ask) { r.in.Detach("C1"); r.clock.Advance(11 * time.Minute) }, "Type `/statefs ask` again"},
		"Slack refuses": {func(_ *testing.T, r *talkRig, _ *core.Ask) { r.slack.FailPost(core.ErrRejected) }, "Slack did not take"},
		"was not public": {func(t *testing.T, r *talkRig, _ *core.Ask) {
			r.clock.Advance(time.Second)
			if err := r.in.SkipToNow(bg, r.link); err != nil {
				t.Fatal(err)
			}
		}, "Type `/statefs ask` again"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTalkRig(t)
			r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
			q := r.question("V1", "q")
			c.set(t, r, &q)
			if name == "left the organization" {
				q.At = r.clock.Now()
			}
			sent, rows := len(r.slack.Sent()), len(r.rows())
			for range 2 {
				if err := r.in.Ask(bg, q); err != nil {
					t.Fatalf("Ask = %v", err)
				}
			}
			if len(r.rows()) != rows || len(r.slack.Sent()) != sent {
				t.Fatal("a refused question went out")
			}
			r.said(t, c.want)
			if said := r.whisper.Said(); said[0].User != q.User || said[0].Channel != "C1" || (len(said) != 1 && name != "link is gone") {
				t.Fatalf("%+v", said)
			}
		})
	}
}

func TestAQuestionWaitsForItsLink(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	if l := r.in.Running(); len(l) != 1 || l[0].Key() != r.link.Key() {
		t.Fatalf("Running = %v", l)
	}
	r.in.Detach("C1")
	q := r.question("V1", "q")
	if err := r.in.Ask(bg, q); !errors.Is(err, core.ErrNotRunning) || len(r.in.Running()) != 0 {
		t.Fatalf("Ask with no link = %v", err)
	}
	r.in.Attach(r.link)
	rows := len(r.rows())
	if err := r.in.Ask(bg, q); err != nil || len(r.rows()) != rows+1 {
		t.Fatalf("Ask with its link = %v", err)
	}
	// a bridge that lets nobody talk refuses
	none := r.inbound(core.InboundConfig{Whisper: r.whisper})
	if err := none.Ask(bg, r.question("V2", "q")); err != nil || len(r.rows()) != rows+1 {
		t.Fatalf("Ask with no Addresser = %v", err)
	}
	r.said(t, "Nobody can talk")
}

func TestQuestionsCountAgainstTheLimit(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	rows := len(r.rows())
	for i := range 21 {
		if err := r.in.Ask(bg, r.question("V"+strings.Repeat("x", i), "q")); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(r.rows()) - rows; n != 20 {
		t.Fatalf("%d questions went through, want 20", n)
	}
	r.said(t, "You sent many messages")
}

func TestShareAgents(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.clock.Advance(time.Minute)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA11", "tester", sessR)
	gone := core.Link{Conversation: "gone", ConversationID: "x", Channel: "C9"}
	if err := r.addr.ShareAgents(bg, []core.Link{gone, r.link}); err != nil {
		t.Fatal(err)
	}
	l, err := r.people.AgentsOf(bg, "ten", "statefs")
	if err != nil || len(l) != 2 || l[0].Handle != "tester" || l[1].Session != sessP {
		t.Fatalf("AgentsOf = %+v, %v; want the last active first", l, err)
	}
	// a link that lets nobody talk is not read
	r.talk(t, core.TalkNobody, r.clock.Now())
	down := errors.New("down")
	r.conv.Fail("Head", down)
	if err := r.addr.ShareAgents(bg, []core.Link{r.link}); err != nil {
		t.Fatalf("nobody can talk: %v", err)
	}
	r.talk(t, core.TalkAll, r.clock.Now()) // the failure still waits: nothing read the conversation
	if err := r.addr.ShareAgents(bg, []core.Link{r.link}); !errors.Is(err, down) {
		t.Fatalf("the conversation is down: %v", err)
	}
	r.people.SetErr(down)
	if err := r.addr.ShareAgents(bg, []core.Link{r.link}); !errors.Is(err, down) {
		t.Fatalf("the store is down: %v", err)
	}
}

func TestOnlyTheGatewayMakesAQuestion(t *testing.T) {
	for _, body := range []string{``, `{}`, `{"type":"event_callback","ask":{"id":"V1"}}`, `{"type":"event_callback","event":{"type":"statefs_ask"}}`} {
		if a, ok := core.ParseAsk([]byte(body)); ok {
			t.Fatalf("%s is a question: %+v", body, a)
		}
	}
	// and a signed event that says it is one is not stored
	w := newDesk(t)
	inbox := core.NewFakeInbox()
	e := core.NewEvents(w.orgs, inbox, core.NewFakeSlackOAuth("s"), w.clock)
	if _, err := e.Handle(bg, []byte(`{"type":"statefs_ask","team_id":"T1","event_id":"E1","event":{},"ask":{"id":"V1"}}`)); err != nil || inbox.Len() != 0 {
		t.Fatalf("Handle = %v, %d rows", err, inbox.Len())
	}
}

// ── the desk ──

// askDesk is a desk with /statefs ask, two agents, and Dana who may talk.
func askDesk(t *testing.T) (*deskWorld, *core.FakeAskForms, *core.FakeInbox) {
	t.Helper()
	w := newDesk(t)
	forms, inbox := &core.FakeAskForms{Bot: "xoxb-a"}, core.NewFakeInbox()
	w.desk.WithAsk(forms, inbox)
	if err := errors.Join(
		w.people.PutPerson(bg, core.Person{Tenant: "ten", Team: "T1", SlackUser: "U1", Member: "dana", ConnectedAt: t0}),
		w.people.SetPermissions(bg, "ten", "T1", "talk", map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedBy: "boss", ChangedAt: t0}}),
		w.people.PutAgents(bg, "ten", "talk", []core.Agent{
			{Handle: "coder-two", Session: sessP, LastActive: t0}, {Handle: "tester", Session: sessR, LastActive: t0.Add(-5 * time.Minute)},
			{Handle: "tester", Session: sessQ, LastActive: t0.Add(-3 * time.Hour)}, {Handle: "old", Session: "x", LastActive: t0.Add(-25 * time.Hour)},
		})); err != nil {
		t.Fatal(err)
	}
	return w, forms, inbox
}

func askCommand(text string) core.SlackCommand {
	return core.SlackCommand{Team: "T1", Channel: "C1", User: "U1", Text: text, Trigger: "trig"}
}

func TestAgentsCommand(t *testing.T) {
	w, _, _ := askDesk(t)
	got, err := w.desk.Command(bg, askCommand("agents"))
	want := "Agents in this channel:\n• coder-two, active now\n• tester #01a26b37, active 5 minutes ago\n• tester #25fde3bf, active 3 hours ago\n\nTo ask one of them something, type `/statefs ask`."
	if err != nil || got != want {
		t.Fatalf("%q, %v", got, err)
	}
	_ = w.people.PutAgents(bg, "ten", "talk", nil)
	for _, word := range []string{"agents", "ask"} {
		if got, err := w.desk.Command(bg, askCommand(word)); err != nil || !strings.Contains(got, "No agent posted") {
			t.Fatalf("%s: %q, %v", word, got, err)
		}
	}
}

func TestAskOpensTheForm(t *testing.T) {
	w, forms, _ := askDesk(t)
	for text, want := range map[string][2]string{
		"ask":                              {"", ""},
		"ask what is up?":                  {"", "what is up?"},
		"Ask coder-two what is up?":        {sessP, "what is up?"},
		"ask  @coder-two":                  {sessP, ""},
		"ask tester hello":                 {"", "tester hello"}, // two agents have the name
		"ask " + strings.Repeat("é", 4000): {"", strings.Repeat("é", core.MaxAskText)},
	} {
		got, err := w.desk.Command(bg, askCommand(text))
		if err != nil || got != "" {
			t.Fatalf("%.30s: %q, %v", text, got, err)
		}
		o := forms.Opened()
		if f := o[len(o)-1]; f.Session != want[0] || f.Text != want[1] || f.Channel != "C1" || len(f.Agents) != 3 {
			t.Fatalf("%.30s: %+v", text, f)
		}
	}
	forms.Err = errors.New("down")
	if _, err := w.desk.Command(bg, askCommand("ask")); !errors.Is(err, forms.Err) {
		t.Fatalf("Slack is down: %v", err)
	}
	if text, err := newDesk(t).desk.Command(bg, askCommand("ask")); err != nil || !strings.HasPrefix(text, "Commands:") {
		t.Fatalf("with no forms: %q, %v", text, err)
	}
}

// refusals are the states in which nobody may ask.
func refusals() map[string]struct {
	set  func(t *testing.T, w *deskWorld, c *core.SlackCommand)
	want string
} {
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	return map[string]struct {
		set  func(t *testing.T, w *deskWorld, c *core.SlackCommand)
		want string
	}{
		"not connected": {func(_ *testing.T, _ *deskWorld, c *core.SlackCommand) { c.User = "U2" }, "/statefs connect"},
		"not linked":    {func(_ *testing.T, _ *deskWorld, c *core.SlackCommand) { c.Channel = "C9" }, "not linked"},
		"Talk is off": {func(t *testing.T, w *deskWorld, _ *core.SlackCommand) {
			must(t, w.people.SetPermissions(bg, "ten", "T1", "talk", map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkNobody, ChangedAt: t0}}))
		}, "Ask an admin of acme"},
		"paused": {func(t *testing.T, w *deskWorld, _ *core.SlackCommand) {
			o, err := w.orgs.Get(bg, "ten")
			o.State = core.OrgPaused
			must(t, errors.Join(err, w.orgs.Put(bg, o)))
		}, "paused"},
	}
}

func TestAskIsRefusedBeforeAFormOpens(t *testing.T) {
	for name, r := range refusals() {
		t.Run(name, func(t *testing.T) {
			for _, word := range []string{"ask", "agents"} {
				w, forms, _ := askDesk(t)
				c := askCommand(word)
				r.set(t, w, &c)
				if got, err := w.desk.Command(bg, c); err != nil || !strings.Contains(got, r.want) || len(forms.Opened()) != 0 {
					t.Fatalf("%s: %q, %v", word, got, err)
				}
			}
		})
	}
}

func form(t *testing.T, a core.Ask) []byte {
	t.Helper()
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSendAskGivesTheQuestionToTheWorker(t *testing.T) {
	w, _, inbox := askDesk(t)
	q := core.Ask{ID: "V1", Team: "T1", Channel: "C1", User: "U1", Session: sessP, Text: "  what is up?\n"}
	for range 2 { // a second click is the same question
		if field, why, err := w.desk.SendAsk(bg, form(t, q)); err != nil || field != "" || why != "" {
			t.Fatalf("SendAsk = %q, %q, %v", field, why, err)
		}
	}
	rows, _ := inbox.Next(bg, "ten", 10)
	if len(rows) != 1 || rows[0].Team != "T1" || !rows[0].ReceivedAt.Equal(t0) {
		t.Fatalf("%+v", rows)
	}
	got, ok := core.ParseAsk(rows[0].Payload)
	if !ok || got.ID != "V1" || got.Channel != "C1" || got.User != "U1" || got.Session != sessP || got.Text != "what is up?" || !got.At.Equal(t0) {
		t.Fatalf("%+v, %v", got, ok)
	}

	for name, c := range map[string]struct {
		mut   func(a *core.Ask)
		field string
	}{
		"no agent":             {func(a *core.Ask) { a.Session = "" }, core.AskFieldAgent},
		"not a session":        {func(a *core.Ask) { a.Session = "everyone" }, core.AskFieldAgent},
		"no text":              {func(a *core.Ask) { a.Text = " \n" }, core.AskFieldText},
		"an unknown workspace": {func(a *core.Ask) { a.Team = "T9" }, core.AskFieldText},
	} {
		bad := q
		bad.ID = "V2"
		c.mut(&bad)
		if field, why, err := w.desk.SendAsk(bg, form(t, bad)); err != nil || field != c.field || why == "" {
			t.Fatalf("%s: %q, %q, %v", name, field, why, err)
		}
	}
	for name, bad := range map[string]core.Ask{"no id": {Team: "T1", Channel: "C1", User: "U1"}, "no user": {ID: "V", Team: "T1", Channel: "C1"}, "a bad user": {ID: "V", Team: "T1", Channel: "C1", User: "U1>"}} {
		if _, _, err := w.desk.SendAsk(bg, form(t, bad)); !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if field, why, err := w.desk.SendAsk(bg, []byte(`not a form`)); field != "" || why != "" || err != nil {
		t.Fatalf("another payload: %q, %q, %v", field, why, err)
	}
	if n := inbox.Len(); n != 1 {
		t.Fatalf("%d rows", n)
	}
	inbox.SetErr(errors.New("down"))
	if _, _, err := w.desk.SendAsk(bg, form(t, q)); err == nil {
		t.Fatal("the inbox is down, and SendAsk says nothing")
	}
	if _, _, err := newDesk(t).desk.SendAsk(bg, form(t, q)); err != nil {
		t.Fatalf("with no forms: %v", err)
	}
}

// What changed while the form was open is checked when it is sent.
func TestSendAskChecksAgain(t *testing.T) {
	for name, r := range refusals() {
		t.Run(name, func(t *testing.T) {
			w, _, inbox := askDesk(t)
			c := askCommand("")
			r.set(t, w, &c)
			field, why, err := w.desk.SendAsk(bg, form(t, core.Ask{ID: "V1", Team: c.Team, Channel: c.Channel, User: c.User, Session: sessP, Text: "q"}))
			if err != nil || field != core.AskFieldText || !strings.Contains(why, r.want) || strings.Contains(why, "`") || inbox.Len() != 0 {
				t.Fatalf("%q, %q, %v", field, why, err)
			}
		})
	}
}

// ownApp gives the organization its own Slack app.
func (w *deskWorld) ownApp(t *testing.T) {
	t.Helper()
	org, err := w.orgs.Get(bg, "ten")
	if err != nil {
		t.Fatal(err)
	}
	org.SealedAppToken = []byte("xapp")
	if err := w.orgs.Put(bg, org); err != nil {
		t.Fatal(err)
	}
}

// A desk serves the workspaces of one kind of app: the statefs Slack app
// over HTTPS, or an organization's own app over Socket Mode. A form opens
// only for the app whose command asked for it.
func TestAskIsForTheAppThatConnectsTheWorkspace(t *testing.T) {
	const other = "another Slack app"
	for name, c := range map[string]struct{ own, socket, works bool }{
		"statefs app, HTTPS":  {false, false, true},
		"own app, its socket": {true, true, true},
		"own app, HTTPS":      {true, false, false},
		"statefs app, socket": {false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			w, forms, inbox := askDesk(t)
			if c.own {
				w.ownApp(t)
			}
			if c.socket {
				w.desk.WithOwnApps()
			}
			got, err := w.desk.Command(bg, askCommand("ask"))
			if err != nil || strings.Contains(got, other) == c.works || len(forms.Opened()) != map[bool]int{true: 1}[c.works] {
				t.Fatalf("the command: %q, %v, %d forms", got, err, len(forms.Opened()))
			}
			// a form that was open before the workspace changed its app
			_, why, err := w.desk.SendAsk(bg, form(t, core.Ask{ID: "V1", Team: "T1", Channel: "C1", User: "U1", Session: sessP, Text: "q"}))
			if err != nil || strings.Contains(why, other) == c.works || inbox.Len() != map[bool]int{true: 1}[c.works] {
				t.Fatalf("the form: %q, %v, %d rows", why, err, inbox.Len())
			}
			click := []byte(`{"id":"c1","team":"T1","channel":"C1","ts":"1.2","user":"U1","question":"` + question1 + `","decided":"approved"}`)
			if handled, err := w.desk.Click(bg, click); !handled || (err == nil) != c.works || (err != nil && !errors.Is(err, core.ErrBadInput)) || inbox.Len() != map[bool]int{true: 2}[c.works] {
				t.Fatalf("the click: %v, %v, %d rows", handled, err, inbox.Len())
			}
		})
	}
}
