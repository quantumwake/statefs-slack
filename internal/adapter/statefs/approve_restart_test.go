package statefs

import (
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The approval across a restart, on the real journal adapter: the journal
// is the only memory that a restart keeps (SPEC-0006 A5).

const (
	restartQuestion = "01J6AAAAAAAAAAAAAAAAAAAA30"
	restartSession  = "25fde3bf-8c08-4b6a-957b-23feaf07ee33"
)

var restartT0 = time.Unix(1765000000, 0)

// restartRig is a link with an approver (U1, dana), on the fake statefs
// journal. start builds the use cases again, as a new process, from the
// journal alone.
type restartRig struct {
	t       *testing.T
	f       *fakeStatefs
	conv    *core.FakeConversations
	slack   *core.FakeSlack
	clock   *core.FakeClock
	whisper *core.FakeWhisperer
	link    core.Link
	out     *core.Outbound
	in      *core.Inbound
	pairs   int
	addr    *core.Addresser
}

func newRestartRig(t *testing.T, maxPairs int) *restartRig {
	t.Helper()
	r := &restartRig{t: t, f: newFakeStatefs(t), conv: core.NewFakeConversations("slack-gateway"), slack: core.NewFakeSlack(restartT0.Add(time.Hour)),
		clock: core.NewFakeClock(restartT0.Add(time.Hour)), whisper: &core.FakeWhisperer{}, pairs: maxPairs}
	r.slack.AddChannel(core.Channel{ID: "C1", Name: "statefs", Member: true})
	r.slack.AddUser("U1", "Dana Fox")
	id := r.conv.Add("statefs")
	r.link = core.Link{Conversation: "statefs", ConversationID: id, Channel: "C1"}
	orgs := core.NewFakeOrgs()
	people := core.NewFakePeople(orgs)
	members := &core.FakeMemberSource{}
	seat := core.Member{Username: "acme.slack-gateway-acme", Kind: "service"}
	members.Set(nil, seat, core.Member{Username: "dana", Kind: core.KindPerson})
	for _, err := range []error{
		orgs.Put(bg, core.Org{Tenant: "ten", TenantSlug: "acme", TeamID: "T1", State: core.OrgConnected}),
		orgs.PutLink(bg, core.LinkRecord{Tenant: "ten", Conversation: "statefs", ConversationID: id, Channel: "C1"}),
		people.PutPerson(bg, core.Person{Tenant: "ten", Team: "T1", SlackUser: "U1", Member: "dana", ConnectedAt: restartT0}),
		people.SetPermissions(bg, "ten", "T1", "statefs", map[string]core.TalkSettings{core.PermApprove: {Mode: core.TalkAll, ChangedBy: "admin", ChangedAt: restartT0}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg := core.AddresserConfig{Tenant: "ten", Org: "acme", Team: "T1", Since: restartT0.Add(-24 * time.Hour)}
	r.addr = core.NewAddresser(cfg, people, core.NewMemberList(members, seat.Username, r.clock), core.NewAgents(r.conv, r.clock), r.clock)
	r.start()
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	return r
}

// start is a new process: a new journal client, and the state from it.
func (r *restartRig) start() {
	r.t.Helper()
	j := NewJournal(r.f.client(), JournalConfig{Owner: "m-bridge", Name: "statefs-slack/T1/journal"})
	state, err := core.LoadState(bg, j, r.pairs, 0, 0, r.clock)
	if err != nil {
		r.t.Fatal(err)
	}
	r.out = core.NewOutbound(core.OutboundConfig{State: state, Identity: "slack-gateway", Buttons: func() bool { return true }}, r.conv, r.slack, j, r.clock)
	r.in = core.NewInbound(core.InboundConfig{State: state, Identity: "slack-gateway", Address: r.addr, Whisper: r.whisper}, r.conv, r.slack, j, r.clock)
	r.in.Attach(r.link)
}

// ask writes a question (it has a position of 0 when it is the first row) and
// answers the click of U1 on its message.
func (r *restartRig) ask(id string) core.Decision {
	r.t.Helper()
	r.conv.Seed(r.link.ConversationID, core.Post{EventID: id, Kind: "post.question", Role: "assistant", Source: "claude-code", Identity: "arch", Participant: "coder-two",
		TSMs: r.clock.Now().UnixMilli(), Text: "May I merge #42?", Session: restartSession, Tags: []string{core.TagApprove}, By: "acme.agent", Position: -1})
	if _, err := r.out.Pump(bg, r.link); err != nil {
		r.t.Fatal(err)
	}
	all := r.slack.Messages("C1")
	r.clock.Advance(time.Second)
	return core.Decision{ID: "click/" + id, Team: "T1", Channel: "C1", TS: all[len(all)-1].TS, User: "U1", Question: id, Decided: core.DecisionApproved, At: r.clock.Now()}
}

func (r *restartRig) answers() (n int) {
	for _, p := range r.conv.Rows(r.link.ConversationID) {
		if p.Kind == "post.answer" {
			n++
		}
	}
	return n
}

func (r *restartRig) said() string {
	all := r.whisper.Said()
	if len(all) == 0 {
		return ""
	}
	return all[len(all)-1].Text
}

// Click, restart, click again: the question is answered once, and the second
// click is told so. This is a position-0 question: the first row.
func TestAnAnsweredQuestionStaysAnsweredAfterARestart(t *testing.T) {
	r := newRestartRig(t, 0)
	d := r.ask(restartQuestion)
	if err := r.in.Decide(bg, d); err != nil || r.answers() != 1 {
		t.Fatalf("Decide = %v, %d answers", err, r.answers())
	}
	r.start()
	d.ID = "click/late"
	d.Decided = core.DecisionRefused
	if err := r.in.Decide(bg, d); err != nil {
		t.Fatal(err)
	}
	if r.answers() != 1 || !strings.Contains(r.said(), "already answered") {
		t.Fatalf("%d answers, said %q", r.answers(), r.said())
	}
}

// A question that was shown before the restart can be answered after it:
// the pair keeps its position (0 is a true position), so the click reads
// the true row.
func TestAQuestionShownBeforeARestartCanBeAnsweredAfterIt(t *testing.T) {
	r := newRestartRig(t, 0)
	d := r.ask(restartQuestion)
	r.start()
	if err := r.in.Decide(bg, d); err != nil || r.answers() != 1 {
		t.Fatalf("Decide = %v, %d answers, said %q", err, r.answers(), r.said())
	}
}

// A pair that v0.4.1 wrote has no position. A click on that question is
// refused, as it was, and the question is never answered by it.
func TestAfterARestartAQuestionOfTheOldVersionCannotBeAnswered(t *testing.T) {
	r := newRestartRig(t, 0)
	d := r.ask(restartQuestion)
	// make the journal what v0.4.1 wrote: no position in a pair, no event
	// id in a decision
	id := r.f.idOf("statefs-slack/T1/journal")
	r.f.mu.Lock()
	for _, rec := range r.f.rows[id] {
		delete(rec, jPosition)
		delete(rec, jConversationID)
	}
	r.f.mu.Unlock()
	r.start()
	if err := r.in.Decide(bg, d); err != nil {
		t.Fatal(err)
	}
	if r.answers() != 0 || !strings.Contains(r.said(), "cannot be answered") {
		t.Fatalf("%d answers, said %q", r.answers(), r.said())
	}
}
