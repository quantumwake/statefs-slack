package core_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// approved is a rig where U1 (dana) approved a question that needs the
// permission needs. It answers the click on Revoke, one minute later.
func approved(t *testing.T, needs string) (approveRig, core.Decision) {
	t.Helper()
	r := newApproveRig(t)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	r.set(t, needs, core.TalkAll, t0)
	d := r.askKind(t, "post.ask_"+needs, actionContent(needs))
	r.decide(t, d)
	if len(r.answerRows()) != 1 {
		t.Fatal("not approved")
	}
	r.clock.Advance(time.Minute)
	d.ID, d.Decided, d.At = "revoke", core.DecisionRevoked, r.clock.Now()
	return r, d
}

func (r approveRig) last(t *testing.T) core.Updated {
	t.Helper()
	all := r.slack.Updates()
	if len(all) == 0 {
		t.Fatal("no message was updated")
	}
	return all[len(all)-1]
}

func (r approveRig) endWindows(t *testing.T) {
	t.Helper()
	if err := r.in.EndWindows(bg, r.link); err != nil {
		t.Fatal(err)
	}
}

func TestRevokeTakesAnApprovalBack(t *testing.T) {
	for _, needs := range []string{core.PermMerge, core.PermRelease, core.PermDelete} {
		t.Run(needs, func(t *testing.T) {
			r, d := approved(t, needs)
			if m := r.last(t); m.Revoke != question1 || m.Buttons != "" || m.Action == "" || m.Decision != "Approved by <@U1> (dana)" {
				t.Fatalf("after the approval: %+v", m)
			}
			r.decide(t, d)
			got := r.answerRows()
			if len(got) != 2 {
				t.Fatalf("%d decisions", len(got))
			}
			yes, no := got[0], got[1]
			a, b := slackInfo(yes), slackInfo(no)
			if no.Kind != "post.decision" || no.EventID == yes.EventID || no.ReplyTo != question1 || no.To != yes.To || no.Text != "Revoked in Slack by dana." ||
				b["decision"] != core.DecisionRevoked || b["question"] != question1 || b["position"] != a["position"] || b["question_kind"] != a["question_kind"] ||
				fmt.Sprint(b["action"]) != fmt.Sprint(a["action"]) || b["reason"] != nil || b["decided_at"] != d.At.UTC().Format("2006-01-02T15:04:05.000Z") {
				t.Fatalf("the revocation: %+v", no)
			}
			want := "Approved by <@U1> (dana)\nRevoked by <@U1> (dana) <!date^" + fmt.Sprint(d.At.Unix()) + "^"
			if m := r.last(t); m.Revoke != "" || m.Buttons != "" || !strings.HasPrefix(m.Decision, want) {
				t.Fatalf("after the revocation: %+v", m)
			}

			// the same click again, another one, and an approval after it
			r.decide(t, d)
			r.said(t, "")
			d.ID, d.At = "again", d.At.Add(time.Second)
			r.decide(t, d)
			r.said(t, "already revoked")
			for _, decided := range []string{core.DecisionApproved, core.DecisionRefused} {
				d.ID, d.Decided = decided, decided
				r.decide(t, d)
				r.said(t, "already answered")
			}
			r.reload(t)
			d.Decided = core.DecisionRevoked
			r.decide(t, d)
			r.said(t, "already revoked")
			if len(r.answerRows()) != 2 {
				t.Fatal("a decision changed after it was revoked")
			}
		})
	}
}

func TestWhatCannotBeRevoked(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, r approveRig, d *core.Decision)
		says   string
	}{
		"the window ended":        {func(t *testing.T, r approveRig, d *core.Decision) { r.clock.Advance(time.Hour); d.At = r.clock.Now() }, "has ended"},
		"another question":        {func(t *testing.T, r approveRig, d *core.Decision) { d.Question = "01J6AAAAAAAAAAAAAAAAAAAA77" }, "cannot be revoked"},
		"another message":         {func(t *testing.T, r approveRig, d *core.Decision) { d.TS = "1.1" }, "cannot be revoked"},
		"a person with no rights": {func(t *testing.T, r approveRig, d *core.Decision) { d.User = "U2" }, "statefs"},
		"a person who cannot approve now": {func(t *testing.T, r approveRig, d *core.Decision) {
			r.approve(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkNobody, t0)
		}, "cannot approve"},
		"the kind is not allowed": {func(t *testing.T, r approveRig, d *core.Decision) {
			r.conv.AllowKinds(r.link.ConversationID, "post.comment")
		}, notAllowed},
	} {
		t.Run(name, func(t *testing.T) {
			r, d := approved(t, core.PermMerge)
			c.change(t, r, &d)
			r.decide(t, d)
			r.said(t, c.says)
			if n := len(r.answerRows()); n != 1 {
				t.Fatalf("%d decisions", n)
			}
		})
	}
	for name, decided := range map[string]string{"a refusal": core.DecisionRefused, "an open question": ""} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			d := r.askKind(t, "post.ask_merge", actionContent(core.PermMerge))
			n := 0
			if decided != "" {
				d.Decided, n = decided, 1
				r.decide(t, d)
				if m := r.last(t); m.Revoke != "" {
					t.Fatalf("a refusal has Revoke: %+v", m)
				}
			}
			d.ID, d.Decided = "revoke", core.DecisionRevoked
			r.decide(t, d)
			r.said(t, "no approval to revoke")
			if len(r.answerRows()) != n {
				t.Fatal("it was revoked")
			}
		})
	}
	t.Run("a usual approval", func(t *testing.T) {
		r := newApproveRig(t)
		d := r.asks(t, question1, nil)
		r.decide(t, d)
		if m := r.last(t); m.Revoke != "" {
			t.Fatalf("%+v", m)
		}
		d.ID, d.Decided = "revoke", core.DecisionRevoked
		r.decide(t, d)
		r.said(t, "has ended")
		if len(r.answerRows()) != 1 {
			t.Fatal("it was revoked")
		}
	})
}

// A person who may only refuse may revoke: it takes a permission away.
func TestAPersonWithApproveOnlyMayRevoke(t *testing.T) {
	r, d := approved(t, core.PermMerge)
	r.set(t, core.PermMerge, core.TalkNobody, t0)
	r.decide(t, d)
	if len(r.answerRows()) != 2 {
		t.Fatalf("%+v", r.whisper.Said())
	}
}

func TestARevocationThatFailsIsTriedAgain(t *testing.T) {
	down := errors.New("down")
	r, d := approved(t, core.PermMerge)
	for _, op := range []string{"Scan", "Append"} {
		r.conv.Fail(op, down)
		if err := r.in.Decide(bg, d); !errors.Is(err, down) {
			t.Fatalf("%s: Decide = %v", op, err)
		}
	}
	if len(r.answerRows()) != 1 {
		t.Fatal("stored")
	}
	// the worker gives it again, after the window: the click was in time
	r.clock.Advance(2 * time.Hour)
	r.decide(t, d)
	if got := r.answerRows(); len(got) != 2 || got[1].TSMs != d.At.UnixMilli() {
		t.Fatalf("%+v", got)
	}
}

func TestTheButtonRevokeGoesWhenTheWindowEnds(t *testing.T) {
	for needs, window := range map[string]time.Duration{core.PermMerge: time.Hour, core.PermRelease: 15 * time.Minute, core.PermDelete: 15 * time.Minute} {
		for name, restart := range map[string]bool{"in the same process": false, "after a restart": true} {
			t.Run(needs+" "+name, func(t *testing.T) {
				r, _ := approved(t, needs) // one minute ago
				r.clock.Advance(window - time.Minute - time.Second)
				if restart {
					r.reload(t)
				}
				n := len(r.slack.Updates())
				r.endWindows(t)
				if len(r.slack.Updates()) != n {
					t.Fatal("the button went too early")
				}
				r.clock.Advance(time.Second)
				r.endWindows(t)
				if m := r.last(t); len(r.slack.Updates()) != n+1 || m.Revoke != "" || m.Buttons != "" || m.Decision != "Approved by <@U1> (dana)" {
					t.Fatalf("%+v", m)
				}
				r.clock.Advance(time.Hour)
				r.endWindows(t)
				if len(r.slack.Updates()) != n+1 {
					t.Fatal("the message was shown again")
				}
			})
		}
	}
}

// A window that ended long before the process began was shown by the one
// before it.
func TestAnOldWindowIsNotShownAgain(t *testing.T) {
	r, _ := approved(t, core.PermMerge)
	r.clock.Advance(3 * time.Hour)
	r.reload(t)
	n := len(r.slack.Updates())
	r.endWindows(t)
	if len(r.slack.Updates()) != n {
		t.Fatal("shown again")
	}
}

func TestAMessageThatSlackDoesNotTakeIsShownLater(t *testing.T) {
	down := errors.New("down")
	r := newApproveRig(t)
	d := r.askKind(t, "post.ask_merge", actionContent(core.PermMerge))
	d.Decided = core.DecisionRefused
	r.slack.Fail("Update", down)
	r.decide(t, d)
	r.endWindows(t)
	if len(r.slack.Updates()) != 0 {
		t.Fatal("tried again at once")
	}
	r.clock.Advance(time.Minute)
	r.conv.Fail("Scan", down)
	if err := r.in.EndWindows(bg, r.link); !errors.Is(err, down) {
		t.Fatalf("EndWindows = %v", err)
	}
	r.endWindows(t)
	if m := r.last(t); m.Buttons != "" || m.Decision != "Refused by <@U1> (dana)" {
		t.Fatalf("%+v", m)
	}

	// Slack never takes it: the gateway stops after six tries.
	r, d = approved(t, core.PermMerge)
	n := len(r.slack.Updates())
	for range 6 {
		r.slack.Fail("Update", down)
	}
	r.decide(t, d)
	for range 12 {
		r.clock.Advance(10 * time.Minute)
		r.endWindows(t)
	}
	if len(r.slack.Updates()) != n {
		t.Fatal("it never stops")
	}
}

// A deleted message never changes a decision.
func TestADeletedQuestionKeepsItsDecision(t *testing.T) {
	r, d := approved(t, core.PermMerge)
	rows := len(r.rows())
	gone := core.Message{Team: "T1", Channel: "C1", User: "U1", Subtype: "message_deleted", DeletedTS: d.TS, TS: core.TSOf(r.clock.Now())}
	if _, err := r.in.HandleMessage(bg, gone); err != nil {
		t.Fatal(err)
	}
	if len(r.rows()) != rows {
		t.Fatal("the delete wrote a post")
	}
	d.ID, d.Decided = "late", core.DecisionRefused
	r.decide(t, d)
	if got := r.answerRows(); len(got) != 1 || slackInfo(got[0])["decision"] != core.DecisionApproved {
		t.Fatalf("%+v", got)
	}
}

func TestTheReasonOfARefusal(t *testing.T) {
	r := newApproveRig(t)
	d := r.askKind(t, "post.ask_merge", actionContent(core.PermMerge))
	d.Decided, d.Reason = core.DecisionRefused, "Not <!channel> today: <https://a.b|click>"
	r.decide(t, d)
	got := r.answerRows()
	if len(got) != 1 || slackInfo(got[0])["reason"] != d.Reason || got[0].Text != "Refused in Slack by dana. Reason from dana: "+d.Reason {
		t.Fatalf("%+v", got)
	}
	if m := r.last(t); !strings.HasPrefix(m.Decision, "Refused by <@U1> (dana): Not ") || strings.Contains(m.Decision, "<!channel>") || strings.Contains(m.Decision, "<https") {
		t.Fatalf("%q", m.Decision)
	}
	// an approval never carries a reason
	r = newApproveRig(t)
	d = r.asks(t, question1, nil)
	d.Reason = "because"
	r.decide(t, d)
	if slackInfo(r.answerRows()[0])["reason"] != nil {
		t.Fatal("an approval has a reason")
	}
}

// The answer is stored, its reply is lost, and the process stops. The next
// one finds the decision in the conversation, and the message shows it.
func TestADecisionThatNoMessageShowsIsShownAfterARestart(t *testing.T) {
	down := errors.New("down")
	r := newApproveRig(t)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	r.set(t, core.PermMerge, core.TalkAll, t0)
	d := r.askKind(t, "post.ask_merge", actionContent(core.PermMerge))
	r.conv.LoseReply(down)
	if err := r.in.Decide(bg, d); !errors.Is(err, down) {
		t.Fatalf("Decide = %v", err)
	}
	if len(r.answerRows()) != 1 || len(r.slack.Updates()) != 0 {
		t.Fatal("the reply was not lost")
	}
	r.reload(t)
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	r.endWindows(t)
	if m := r.last(t); m.Revoke != question1 || m.Decision != "Approved by <@U1> (dana)" {
		t.Fatalf("%+v", m)
	}
}

// Slack did not take a revocation, and the process stopped.
func TestARevocationThatNoMessageShowsIsShownAfterARestart(t *testing.T) {
	r, d := approved(t, core.PermMerge)
	r.slack.Fail("Update", errors.New("down"))
	r.decide(t, d)
	r.reload(t)
	r.endWindows(t)
	if m := r.last(t); m.Revoke != "" || !strings.Contains(m.Decision, "Revoked by") {
		t.Fatalf("%+v", m)
	}
}

// One conversation in three channels: each message shows the decision,
// whatever the channel of the click, also when a later row has the id of the
// question. The approval can be revoked in each.
func TestTheMessagesOfAllChannelsShowTheDecision(t *testing.T) {
	r := newApproveRig(t)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	r.set(t, core.PermMerge, core.TalkAll, t0)
	var others []core.Link
	for _, channel := range []string{"C2", "C3"} {
		l := core.Link{Conversation: r.link.Conversation, ConversationID: r.link.ConversationID, Channel: channel}
		r.slack.AddChannel(core.Channel{ID: channel, Name: channel, Member: true})
		r.in.Attach(l)
		others = append(others, l)
	}
	pump := func() {
		t.Helper()
		for _, l := range others {
			if _, err := r.out.Pump(bg, l); err != nil {
				t.Fatal(err)
			}
			if err := r.in.EndWindows(bg, l); err != nil {
				t.Fatal(err)
			}
		}
	}
	pump()
	d := r.askKind(t, "post.ask_merge", actionContent(core.PermMerge))
	pump()
	shown := map[string]string{}
	for _, l := range others {
		all := r.slack.Messages(l.Channel)
		shown[l.Channel] = all[len(all)-1].TS
	}
	r.post(question1, "post.comment", "a later row with the same id", nil)
	pump()

	check := func(what string, right func(core.Updated) bool) {
		t.Helper()
		last := map[string]core.Updated{}
		for _, m := range r.slack.Updates() {
			last[m.Channel+m.TS] = m
		}
		for channel, ts := range shown {
			if m, ok := last[channel+ts]; !ok || !right(m) {
				t.Errorf("%s, %s: %+v", what, channel, m)
			}
		}
	}
	r.decide(t, d)
	pump()
	check("after the approval", func(m core.Updated) bool { return m.Revoke == question1 && m.Buttons == "" })
	d.ID, d.Decided, d.At = "revoke", core.DecisionRevoked, r.clock.Now()
	r.decide(t, d)
	pump()
	check("after the revocation", func(m core.Updated) bool { return m.Revoke == "" && strings.Contains(m.Decision, "Revoked by") })
}

// The link does not run. A click on Approve is given up after 10 minutes, and
// one on Revoke is kept while an approval can last.
func TestARevocationWaitsForItsLink(t *testing.T) {
	r, d := approved(t, core.PermMerge)
	r.in.Detach("C1")
	r.clock.Advance(50 * time.Minute)
	if err := r.in.Decide(bg, d); !errors.Is(err, core.ErrNotRunning) {
		t.Fatalf("Decide = %v", err)
	}
	r.in.Attach(r.link)
	r.decide(t, d)
	if len(r.answerRows()) != 2 {
		t.Fatal("not revoked")
	}
	r.in.Detach("C1")
	r.clock.Advance(time.Hour)
	r.decide(t, d)
	r.said(t, "has ended now")
}

// A person with no right makes the gateway read nothing of the conversation.
func TestARevokeChecksThePersonFirst(t *testing.T) {
	r, d := approved(t, core.PermMerge)
	d.User = "U2"
	r.conv.Fail("Scan", nil) // the read of the question
	r.conv.Fail("Scan", errors.New("a read that nobody needs"))
	r.decide(t, d)
}
