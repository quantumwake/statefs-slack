package core_test

import (
	"errors"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// A question is one row of one conversation. Two links of one organization
// can hold rows with the same event id (a writer chooses it), so the memory of
// a click that is not stored yet, and of a question that was answered, is for
// the conversation and the id, never for the id alone.

// second adds a link #sandbox (conversation "sandbox", channel C2) where U1
// has Instruct and Merge, while in #prod (the rig's own link) U1 has Approve
// only. It answers the link.
func (r approveRig) second(t *testing.T) core.Link {
	t.Helper()
	id := r.conv.Add("sandbox")
	l := core.Link{Conversation: "sandbox", ConversationID: id, Channel: "C2"}
	r.slack.AddChannel(core.Channel{ID: "C2", Name: "sandbox", Member: true})
	if err := r.orgs.PutLink(bg, core.LinkRecord{Tenant: "ten", Conversation: "sandbox", ConversationID: id, Channel: "C2"}); err != nil {
		t.Fatal(err)
	}
	set := func(perm string) {
		if err := r.people.SetPermissions(bg, "ten", "T1", "sandbox", map[string]core.TalkSettings{perm: {Mode: core.TalkAll, ChangedBy: "admin", ChangedAt: t0}}); err != nil {
			t.Fatal(err)
		}
	}
	set(core.PermInstruct)
	set(core.PermMerge)
	r.in.Attach(l)
	if _, err := r.out.Pump(bg, l); err != nil {
		t.Fatal(err)
	}
	if _, err := r.in.CatchUp(bg, l); err != nil {
		t.Fatal(err)
	}
	return l
}

// both writes the same question (id, needs=merge) at position 0 of the two
// conversations, shows both, and answers the click of U1 on each.
func (r approveRig) both(t *testing.T, sandbox core.Link) (prod, sand core.Decision) {
	t.Helper()
	q := core.Post{EventID: question1, Kind: "post.question", Role: "assistant", Source: "claude-code", Identity: "arch", Participant: "reporter",
		TSMs: 1, Text: "Merge #42 to main?", Session: sessP, Tags: []string{core.TagApprove}, Content: map[string]any{"needs": "merge", "action": actionOf("merge")}, Position: -1, By: "acme.agent"}
	r.conv.Seed(r.link.ConversationID, q)
	r.conv.Seed(sandbox.ConversationID, q)
	for _, l := range []core.Link{r.link, sandbox} {
		if _, err := r.out.Pump(bg, l); err != nil {
			t.Fatal(err)
		}
	}
	r.clock.Advance(1e9)
	sent := r.slack.Sent()
	shown := sent[len(sent)-1].Shown
	click := func(channel string) core.Decision {
		all := r.slack.Messages(channel)
		return core.Decision{ID: "click/" + channel, Team: "T1", Channel: channel, TS: all[len(all)-1].TS, User: "U1", Question: question1, Shown: shown, Decided: core.DecisionApproved, At: r.clock.Now()}
	}
	return click("C1"), click("C2")
}

func answersIn(r approveRig, conversationID string) (out []core.Post) {
	for _, p := range r.conv.Rows(conversationID) {
		if p.Kind == "post.answer" {
			out = append(out, p)
		}
	}
	return out
}

func TestAClickInOneConversationNeverAnswersTheOther(t *testing.T) {
	down := errors.New("down")
	for _, decided := range []string{core.DecisionApproved, core.DecisionRefused} {
		t.Run(decided, func(t *testing.T) {
			r := newApproveRig(t)
			sand := r.second(t)
			prod, sandbox := r.both(t, sand)
			// the approval in #sandbox fails to store, one time
			r.conv.Fail("Append", down)
			if err := r.in.Decide(bg, sandbox); !errors.Is(err, down) {
				t.Fatalf("Decide = %v", err)
			}
			// the click in #prod: Approve only there
			prod.Decided = decided
			if err := r.in.Decide(bg, prod); err != nil {
				t.Fatalf("Decide in prod = %v", err)
			}
			got := answersIn(r, r.link.ConversationID)
			switch decided {
			case core.DecisionApproved:
				if len(got) != 0 {
					t.Fatalf("a click in #sandbox approved a merge in #prod: %+v", slackInfo(got[0]))
				}
			case core.DecisionRefused:
				// a refusal of Approve is fine in #prod: its own, with its own channel
				if len(got) != 1 || slackInfo(got[0])["decision"] != core.DecisionRefused || slackInfo(got[0])["channel"] != "C1" {
					t.Fatalf("%+v", got)
				}
			}
			// the true click of #sandbox still works
			if err := r.in.Decide(bg, sandbox); err != nil {
				t.Fatal(err)
			}
			if sa := answersIn(r, sand.ConversationID); len(sa) != 1 || slackInfo(sa[0])["decision"] != core.DecisionApproved || slackInfo(sa[0])["channel"] != "C2" {
				t.Fatalf("%+v", sa)
			}
		})
	}
}

func TestAnAnswerInOneConversationDoesNotCloseTheOther(t *testing.T) {
	for name, restart := range map[string]bool{"in the same process": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			sand := r.second(t)
			prod, sandbox := r.both(t, sand)
			if err := r.in.Decide(bg, sandbox); err != nil {
				t.Fatal(err)
			}
			if len(answersIn(r, sand.ConversationID)) != 1 {
				t.Fatal("no answer in #sandbox")
			}
			if restart {
				r.reload(t)
				r.in.Attach(sand)
			}
			// the same click again in #sandbox: answered
			r.decide(t, sandbox)
			r.said(t, "already answered")
			// #prod is open: an approval there needs Merge, and U1 has not
			r.decide(t, prod)
			if len(answersIn(r, r.link.ConversationID)) != 0 {
				t.Fatal("an approval without Merge counted in #prod")
			}
			// a refusal there counts, and it is its own answer
			prod.Decided, prod.ID = core.DecisionRefused, "again"
			r.decide(t, prod)
			if got := answersIn(r, r.link.ConversationID); len(got) != 1 || slackInfo(got[0])["decision"] != core.DecisionRefused || slackInfo(got[0])["channel"] != "C1" {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A decision that was stored by v0.4.1 has no knowledge of conversations only
// when its row has none: it closes the id in every conversation (it never gives
// a yes), and it never opens a question again.
func TestAnOldDecisionEntryWithNoConversationClosesTheId(t *testing.T) {
	r := newApproveRig(t)
	sand := r.second(t)
	prod, sandbox := r.both(t, sand)
	if err := r.jr.Record(bg, []core.JournalEntry{{Type: core.EntryDecision, EventID: question1, Channel: "C2", TS: sandbox.TS, Dir: core.DecisionApproved}}); err != nil {
		t.Fatal(err)
	}
	r.reload(t)
	r.in.Attach(sand)
	r.decide(t, sandbox)
	prod.Decided = core.DecisionRefused
	r.decide(t, prod)
	if len(answersIn(r, sand.ConversationID))+len(answersIn(r, r.link.ConversationID)) != 0 {
		t.Fatal("an old entry with no conversation opened a question")
	}
	r.said(t, "already answered")
}

// Two link names can hold one conversation (one conversation id) in two
// channels. Rights belong to the link, a decision belongs to the stored
// question: the first decision counts, from whatever channel it comes.

// twin adds the link "alias": the same conversation as the rig's link, in
// channel C2, where U1 may approve too. It answers the link and the clicks
// of U1 on the message of each channel, for one question.
func (r approveRig) twin(t *testing.T) (alias core.Link, c1, c2 core.Decision) {
	t.Helper()
	alias = core.Link{Conversation: "alias", ConversationID: r.link.ConversationID, Channel: "C2"}
	r.slack.AddChannel(core.Channel{ID: "C2", Name: "second", Member: true})
	if err := r.orgs.PutLink(bg, core.LinkRecord{Tenant: "ten", Conversation: "alias", ConversationID: alias.ConversationID, Channel: "C2"}); err != nil {
		t.Fatal(err)
	}
	if err := r.people.SetPermissions(bg, "ten", "T1", "alias", map[string]core.TalkSettings{core.PermApprove: {Mode: core.TalkAll, ChangedBy: "admin", ChangedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	r.in.Attach(alias)
	if _, err := r.out.Pump(bg, alias); err != nil {
		t.Fatal(err)
	}
	c1 = r.asks(t, question1, nil)
	if _, err := r.out.Pump(bg, alias); err != nil {
		t.Fatal(err)
	}
	all := r.slack.Messages("C2")
	if len(all) == 0 {
		t.Fatal("the second channel shows nothing")
	}
	c2 = c1
	c2.ID, c2.Channel, c2.TS = "click/C2", "C2", all[len(all)-1].TS
	return alias, c1, c2
}

func TestOneQuestionInTwoChannelsHasOneAnswer(t *testing.T) {
	down := errors.New("down")
	for name, c := range map[string]struct {
		lose    bool // the first answer is stored, the reply is lost: the first click fails
		restart bool
		first   func(c1, c2 core.Decision) (a, b core.Decision)
	}{
		"refuse in C1, approve in C2": {first: func(c1, c2 core.Decision) (core.Decision, core.Decision) {
			c1.Decided = core.DecisionRefused
			return c1, c2
		}},
		"approve in C2, refuse in C1": {first: func(c1, c2 core.Decision) (core.Decision, core.Decision) {
			c1.Decided = core.DecisionRefused
			return c2, c1
		}},
		"refuse in C1, restart, approve in C2": {restart: true, first: func(c1, c2 core.Decision) (core.Decision, core.Decision) {
			c1.Decided = core.DecisionRefused
			return c1, c2
		}},
		"the reply is lost, then the other click": {lose: true, first: func(c1, c2 core.Decision) (core.Decision, core.Decision) {
			c2.Decided = core.DecisionRefused
			return c1, c2
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			_, c1, c2 := r.twin(t)
			a, b := c.first(c1, c2)
			if c.lose {
				r.conv.Fail("Append", down)
				if err := r.in.Decide(bg, a); !errors.Is(err, down) {
					t.Fatalf("Decide = %v", err)
				}
				// the next click, from the other channel, writes the first decision
				if err := r.in.Decide(bg, b); err != nil {
					t.Fatal(err)
				}
				r.said(t, "already answered")
			} else {
				r.decide(t, a)
				if c.restart {
					r.reload(t)
					r.in.Attach(core.Link{Conversation: "alias", ConversationID: r.link.ConversationID, Channel: "C2"})
				}
				r.decide(t, b)
				r.said(t, "already answered")
			}
			got := answersIn(r, r.link.ConversationID)
			if len(got) != 1 {
				t.Fatalf("%d answers: %+v", len(got), got)
			}
			if want := a.Decided; slackInfo(got[0])["decision"] != want || slackInfo(got[0])["channel"] != a.Channel {
				t.Fatalf("the first decision (%s in %s) did not count: %+v", want, a.Channel, slackInfo(got[0]))
			}
		})
	}
}
