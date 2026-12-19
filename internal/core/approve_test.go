package core_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

const question1 = "01J6AAAAAAAAAAAAAAAAAAAA30"

// approveRig is a talkRig where U1 (dana) may approve and Talk is off: the
// two permissions are apart.
type approveRig struct{ *talkRig }

func newApproveRig(t *testing.T) approveRig {
	t.Helper()
	r := approveRig{newTalkRig(t)}
	r.talk(t, core.TalkNobody, t0)
	r.approve(t, core.TalkAll, t0)
	r.restart(t)
	return r
}

func (r approveRig) restart(t *testing.T) {
	t.Helper()
	r.talkRig.restart(t)
	r.out = r.outbound(core.OutboundConfig{Buttons: func() bool { return true }})
}

// reload is a restart of the process: the state comes from the journal.
func (r approveRig) reload(t *testing.T) {
	t.Helper()
	state, err := core.LoadState(bg, r.jr, 0, 0, 0, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	r.state = state
	r.restart(t)
}

func (r approveRig) approve(t *testing.T, mode string, at time.Time, people ...core.TalkPerson) {
	t.Helper()
	if err := r.people.SetPermissions(bg, "ten", "T1", "statefs", map[string]core.TalkSettings{core.PermApprove: {Mode: mode, People: people, ChangedBy: "admin", ChangedAt: at}}); err != nil {
		t.Fatal(err)
	}
}

// asks makes an agent ask for an approval, and answers the click of U1 on
// its button, one second later.
func (r approveRig) asks(t *testing.T, id string, change func(*core.Post)) core.Decision {
	t.Helper()
	r.post(id, "post.question", "May I merge #42?", func(p *core.Post) {
		p.Participant, p.Session, p.Tags, p.TSMs, p.By = "coder-two", sessP, []string{core.TagApprove}, r.clock.Now().UnixMilli(), "acme.agent"
		if change != nil {
			change(p)
		}
	})
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	all := r.slack.Messages("C1")
	r.clock.Advance(time.Second)
	sent := r.slack.Sent()
	return core.Decision{ID: "click/" + id, Team: "T1", Channel: "C1", TS: all[len(all)-1].TS, User: "U1", Question: id, Shown: sent[len(sent)-1].Shown, Decided: core.DecisionApproved, At: r.clock.Now()}
}

func (r approveRig) decide(t *testing.T, d core.Decision) {
	t.Helper()
	if err := r.in.Decide(bg, d); err != nil {
		t.Fatalf("Decide = %v", err)
	}
}

func TestAClickAnswersTheAgent(t *testing.T) {
	for decided, word := range map[string]string{core.DecisionApproved: "Approved", core.DecisionRefused: "Refused"} {
		t.Run(decided, func(t *testing.T) {
			r := newApproveRig(t)
			d := r.asks(t, question1, nil)
			d.Decided = decided
			out := r.slack.Sent()
			if m := out[len(out)-1]; m.Buttons != question1 || !strings.Contains(m.Context, "account `acme.agent`") {
				t.Fatalf("the question in Slack: %+v", m)
			}
			rows := len(r.rows())
			r.decide(t, d)
			got := r.rows()
			if len(got) != rows+1 {
				t.Fatalf("%d new posts", len(got)-rows)
			}
			p, info := got[rows], slackInfo(got[rows])
			if p.Kind != "post.answer" || p.To != sessP || p.ReplyTo != question1 || p.Text != word+" in Slack by dana." || p.Identity != "slack:U1" || p.Participant != "slack:dana-fox" ||
				info["decision"] != decided || info["question"] != question1 || info["member"] != "dana" || info["user"] != "U1" || info["address"] != core.AddressButton {
				t.Fatalf("the answer: %+v", p)
			}
			up := r.slack.Updates()
			if len(up) != 1 || up[0].TS != d.TS || up[0].Buttons != "" || up[0].Decision != word+" by <@U1> (dana)" || !strings.Contains(up[0].Markdown, "merge #42") {
				t.Fatalf("the message after: %+v", up)
			}
			r.said(t, "")

			// the same click again, another click, and a click after a restart
			r.decide(t, d)
			r.said(t, "already answered")
			d.ID, d.Decided = "other", core.DecisionRefused
			r.decide(t, d)
			r.reload(t)
			r.decide(t, d)
			// the answer does not come back to Slack
			sent := len(r.slack.Sent())
			if _, err := r.out.Pump(bg, r.link); err != nil {
				t.Fatal(err)
			}
			if len(r.rows()) != rows+1 || len(r.slack.Updates()) != 1 || len(r.slack.Sent()) != sent {
				t.Fatal("a question was answered two times")
			}
		})
	}
}

func TestWhoCannotApprove(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(t *testing.T, r approveRig, d *core.Decision)
		want string
	}{
		"not connected": {func(_ *testing.T, _ approveRig, d *core.Decision) { d.User = "U2" }, "/statefs connect"},
		"only Talk": {func(t *testing.T, r approveRig, _ *core.Decision) {
			r.talk(t, core.TalkAll, t0)
			r.approve(t, core.TalkNobody, t0)
		}, "You cannot approve in this channel"},
		"somebody else is selected": {func(t *testing.T, r approveRig, _ *core.Decision) {
			r.approve(t, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U2"})
		}, "You cannot approve in this channel"},
		"left the organization": {func(_ *testing.T, r approveRig, d *core.Decision) {
			r.members.Set(nil, gatewaySeat, person("eve"))
			r.clock.Advance(11 * time.Minute)
			d.At = r.clock.Now()
		}, "not in acme any more"},
		"the directory does not answer": {func(_ *testing.T, r approveRig, d *core.Decision) {
			r.members.Set(core.ErrNotAdmin)
			r.clock.Advance(11 * time.Minute)
			d.At = r.clock.Now()
		}, "cannot check your account"},
		"the click is older than the permission": {func(t *testing.T, r approveRig, d *core.Decision) {
			r.approve(t, core.TalkNobody, t0)
			r.approve(t, core.TalkAll, d.At.Add(time.Minute))
		}, "older than your permission"},
		"the click waited too long": {func(_ *testing.T, r approveRig, _ *core.Decision) { r.clock.Advance(11 * time.Minute) }, "Click again"},
		"the link is gone": {func(_ *testing.T, r approveRig, _ *core.Decision) {
			r.in.Detach("C1")
			r.clock.Advance(11 * time.Minute)
		}, "Click again"},
		"the question is a day old": {func(_ *testing.T, r approveRig, d *core.Decision) {
			r.clock.Advance(25 * time.Hour)
			d.At = r.clock.Now()
		}, "cannot be answered any more"},
		"the button names another question":       {func(_ *testing.T, _ approveRig, d *core.Decision) { d.Question = "01J6AAAAAAAAAAAAAAAAAAAA31" }, "cannot be answered any more"},
		"a message that the bridge does not know": {func(_ *testing.T, _ approveRig, d *core.Decision) { d.TS = "1.000001" }, "cannot be answered any more"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			d := r.asks(t, question1, nil)
			c.set(t, r, &d)
			rows := len(r.rows())
			r.decide(t, d)
			if len(r.rows()) != rows || len(r.slack.Updates()) != 0 {
				t.Fatal("the click counted")
			}
			r.said(t, c.want)
			if said := r.whisper.Said(); len(said) != 1 || said[0].User != d.User {
				t.Fatalf("%+v", said)
			}
		})
	}
}

// A click that does not count leaves the question open for a person who may.
func TestARefusedClickDoesNotUseUpTheQuestion(t *testing.T) {
	r := newApproveRig(t)
	d := r.asks(t, question1, nil)
	rows := len(r.rows())
	stranger := d
	stranger.ID, stranger.User = "stranger", "U2"
	r.decide(t, stranger)
	r.decide(t, d)
	if len(r.rows()) != rows+1 {
		t.Fatal("the click of a person who may approve did not count")
	}
}

func TestOnlyAnApprovalQuestionHasButtons(t *testing.T) {
	for name, change := range map[string]func(*core.Post){
		"no tag":          func(p *core.Post) { p.Tags = nil },
		"not a question":  func(p *core.Post) { p.Kind = "post.comment" },
		"no full session": func(p *core.Post) { p.Session = "coder-two" },
		"no text":         func(p *core.Post) { p.Text = " " },
		"cut":             func(p *core.Post) { p.Text = strings.Repeat("long ", 10000) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			d := r.asks(t, question1, change)
			out := r.slack.Sent()
			if m := out[len(out)-1]; m.Buttons != "" || strings.Contains(m.Context, "account") {
				t.Fatalf("%+v", m)
			}
			if name == "no text" || name == "cut" {
				return // the post asks; only the message has no buttons
			}
			rows := len(r.rows())
			r.decide(t, d)
			if len(r.rows()) != rows {
				t.Fatal("a click answered it")
			}
			r.said(t, "cannot be answered any more")
		})
	}
	// where clicks do not reach the gateway there are no buttons
	r := newApproveRig(t)
	r.out = r.outbound(core.OutboundConfig{})
	r.asks(t, question1, nil)
	if out := r.slack.Sent(); out[len(out)-1].Buttons != "" {
		t.Fatal("buttons that go nowhere")
	}
}

// Whatever fails, a question gets one answer.
func TestAClickIsTriedAgainAndNeverDoubled(t *testing.T) {
	down := errors.New("down")
	r := newApproveRig(t)
	rows := 0
	for i, f := range []struct {
		name string
		fail func()
	}{
		{"the store of people", func() { r.people.SetErr(down) }},
		{"the read of the question", func() { r.conv.Fail("Scan", down) }},
		{"the append", func() { r.conv.Fail("Append", down) }},
	} {
		d := r.asks(t, fmt.Sprintf("01J6AAAAAAAAAAAAAAAAAAAA4%d", i), nil)
		rows = len(r.rows())
		f.fail()
		if err := r.in.Decide(bg, d); !errors.Is(err, down) {
			t.Fatalf("%s is down: Decide = %v", f.name, err)
		}
		r.people.SetErr(nil)
		r.decide(t, d)
		if len(r.rows()) != rows+1 {
			t.Fatalf("after %s: %d answers", f.name, len(r.rows())-rows)
		}
	}
	r.said(t, "")

	// The journal is down: the decision counts, and is written later.
	d := r.asks(t, "01J6AAAAAAAAAAAAAAAAAAAA50", nil)
	r.jr.FailRecord(down)
	r.decide(t, d)
	if _, err := r.in.Drain(bg, r.link); err != nil {
		t.Fatal(err)
	}
	e := r.jr.Entries()
	if last := e[len(e)-1]; last.Type != core.EntryDecision || last.EventID != d.Question {
		t.Fatalf("the decision was lost: %+v", last)
	}

	// Slack is down: the buttons stay, and the decision counts.
	d = r.asks(t, "01J6AAAAAAAAAAAAAAAAAAAA51", nil)
	rows = len(r.rows())
	r.slack.Fail("Update", down)
	r.decide(t, d)
	if len(r.rows()) != rows+1 {
		t.Fatal("the decision was lost")
	}
}

// An append whose reply was lost may be stored. So the next click, also the
// opposite one, stores the first decision and not its own.
func TestTheFirstDecisionCountsWhenItsAppendFailed(t *testing.T) {
	down := errors.New("down")
	r := newApproveRig(t)
	d := r.asks(t, question1, nil)
	rows := len(r.rows())
	r.conv.Fail("Append", down)
	if err := r.in.Decide(bg, d); !errors.Is(err, down) {
		t.Fatalf("Decide = %v", err)
	}
	other := d
	other.ID, other.Decided = "other", core.DecisionRefused
	r.decide(t, other)
	got := r.rows()
	if len(got) != rows+1 || slackInfo(got[rows])["decision"] != core.DecisionApproved {
		t.Fatalf("%+v", got[rows:])
	}
	r.said(t, "already answered")
	if up := r.slack.Updates(); len(up) != 1 || !strings.HasPrefix(up[0].Decision, "Approved") {
		t.Fatalf("%+v", up)
	}
	r.decide(t, d)
	if len(r.rows()) != rows+1 {
		t.Fatal("two answers")
	}
}

// The conversation itself tells that a question was answered, also when the
// journal does not.
func TestAnAnswerInTheConversationClosesTheQuestion(t *testing.T) {
	r := newApproveRig(t)
	d := r.asks(t, question1, nil)
	r.post("01J6AAAAAAAAAAAAAAAAAAAA60", "post.answer", "Approved", func(p *core.Post) {
		p.Source, p.By, p.Tags, p.ReplyTo = core.SourceBridge, "", []string{core.TagBridge, core.TagSlack}, question1
		p.Content = map[string]any{"slack": map[string]any{"decision": core.DecisionApproved}}
	})
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	rows := len(r.rows())
	r.decide(t, d)
	if len(r.rows()) != rows {
		t.Fatal("a second answer")
	}
	r.said(t, "already answered")
}

func TestAClickWaitsForItsLink(t *testing.T) {
	r := newApproveRig(t)
	d := r.asks(t, question1, nil)
	r.in.Detach("C1")
	if err := r.in.Decide(bg, d); !errors.Is(err, core.ErrNotRunning) {
		t.Fatalf("Decide = %v", err)
	}
	r.in.Attach(r.link)
	rows := len(r.rows())
	odd := d
	odd.Decided = "maybe"
	r.decide(t, odd)
	if len(r.rows()) != rows {
		t.Fatal("a word that is no decision counted")
	}
	// with no addresser nobody may approve
	r.in = r.inbound(core.InboundConfig{Whisper: r.whisper})
	r.decide(t, d)
	r.said(t, "Nobody can approve")
	if len(r.rows()) != rows {
		t.Fatal("it counted")
	}
}

func TestClickStoresTheDecision(t *testing.T) {
	w, _, inbox := askDesk(t)
	ok := `{"id":"c1","team":"T1","channel":"C1","ts":"1.2","user":"U1","question":"` + question1 + `","decided":"approved"}`
	if handled, err := w.desk.Click(bg, []byte(`{}`)); handled || err != nil {
		t.Fatalf("no click = %v, %v", handled, err)
	}
	for _, bad := range []string{strings.Replace(ok, question1, "x", 1), strings.Replace(ok, `"U1"`, `"U1>"`, 1), strings.Replace(ok, `"C1"`, `""`, 1)} {
		if handled, err := w.desk.Click(bg, []byte(bad)); !handled || !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("%s = %v, %v", bad, handled, err)
		}
	}
	if handled, err := w.desk.Click(bg, []byte(strings.Replace(ok, `"T1"`, `"T9"`, 1))); !handled || !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("an unknown workspace = %v, %v", handled, err)
	}
	before := inbox.Len()
	for range 2 { // Slack sends a click again
		if handled, err := w.desk.Click(bg, []byte(ok)); !handled || err != nil {
			t.Fatalf("Click = %v, %v", handled, err)
		}
	}
	if inbox.Len() != before+1 {
		t.Fatalf("%d rows", inbox.Len()-before)
	}
	if _, ok := core.ParseDecision([]byte(`{"type":"event_callback"}`)); ok {
		t.Fatal("an event is a decision")
	}
}

// Refuse opens a form, and stores nothing until the person sends it.
func TestRefuseAsksForTheReason(t *testing.T) {
	w, forms, inbox := askDesk(t)
	click := `{"id":"c1","team":"T1","channel":"C1","ts":"1.2","user":"U1","question":"` + question1 + `","decided":"refused"}`
	if handled, err := w.desk.Click(bg, []byte(click)); !handled || err != nil {
		t.Fatalf("Click = %v, %v", handled, err)
	}
	if got := forms.Refusing(); len(got) != 1 || got[0].Question != question1 || got[0].TS != "1.2" || inbox.Len() != 0 {
		t.Fatalf("the form %+v, %d rows", got, inbox.Len())
	}
	// Slack does not open it: the person sees an error at the button
	forms.Err = errors.New("down")
	if handled, err := w.desk.Click(bg, []byte(click)); !handled || err == nil || inbox.Len() != 0 {
		t.Fatalf("Click = %v, %v", handled, err)
	}

	send := func(reason, team, question string) (string, error) {
		t.Helper()
		form, err := json.Marshal(map[string]any{"refusal": core.Decision{ID: "T1/refuse/V1", Team: team, Channel: "C1", TS: "1.2", User: "U1", Question: question, Reason: reason}})
		if err != nil {
			t.Fatal(err)
		}
		field, why, err := w.desk.SendAsk(bg, form)
		if (why == "") != (field == "") || (why != "" && field != core.AskFieldText) {
			t.Fatalf("field %q, why %q", field, why)
		}
		return why, err
	}
	if why, err := send("the key is AKIAIOSFODNN7EXAMPLE", "T1", question1); why == "" || err != nil || inbox.Len() != 0 {
		t.Fatalf("a secret: %q, %v, %d rows", why, err, inbox.Len())
	}
	if _, err := send("x", "T1", "x"); !errors.Is(err, core.ErrBadInput) {
		t.Fatalf("a bad question: %v", err)
	}
	if _, err := send("x", "T9", question1); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("an unknown workspace: %v", err)
	}
	for range 2 { // Slack sends a form again
		if why, err := send("  "+strings.Repeat("é", core.MaxReason+5)+" ", "T1", question1); why != "" || err != nil || inbox.Len() != 1 {
			t.Fatalf("%q, %v, %d rows", why, err, inbox.Len())
		}
	}
	rows, err := inbox.Next(bg, "ten", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	d, ok := core.ParseDecision(rows[0].Payload)
	if !ok || d.Decided != core.DecisionRefused || len([]rune(d.Reason)) != core.MaxReason || d.At.IsZero() {
		t.Fatalf("%+v", d)
	}
}

// A reason is one line of characters that a person can see.
func TestTheReasonIsOneLine(t *testing.T) {
	for in, want := range map[string]string{
		"no\n\n*Approved by* \u202edana": "no *Approved by* dana", "\u200b \t\n": "", "très tard, 日本": "très tard, 日本",
	} {
		w, _, inbox := askDesk(t)
		form, err := json.Marshal(map[string]any{"refusal": core.Decision{ID: "T1/refuse/V1", Team: "T1", Channel: "C1", TS: "1.2", User: "U1", Question: question1, Reason: in}})
		if err != nil {
			t.Fatal(err)
		}
		if _, why, err := w.desk.SendAsk(bg, form); why != "" || err != nil {
			t.Fatalf("%q, %v", why, err)
		}
		rows, err := inbox.Next(bg, "ten", 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("%d rows, %v", len(rows), err)
		}
		if d, ok := core.ParseDecision(rows[0].Payload); !ok || d.Reason != want {
			t.Errorf("%q became %q, want %q", in, d.Reason, want)
		}
	}
}
