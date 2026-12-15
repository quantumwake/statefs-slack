package core_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The full session ids of three agents.
const (
	sessP = "25fde3bf-8c08-4b6a-957b-23feaf07ee33"
	sessR = "01a26b37-1111-7222-8333-444455556666"
	sessQ = "25fde3bf-0000-4000-8000-000000000000" // the same first 8 characters as sessP
)

// talkRig is a rig whose link has "talk to agents": the organization "ten"
// (acme) owns the workspace T1, and U1 (Dana) is connected to dana.
type talkRig struct {
	*rig
	orgs    *core.FakeOrgs
	people  *core.FakePeople
	members *core.FakeMemberSource
	whisper *core.FakeWhisperer
	cfg     core.AddresserConfig
	addr    *core.Addresser
	out     *core.Outbound
	in      *core.Inbound
}

func person(name string) core.Member { return core.Member{Username: name, Kind: core.KindPerson} }

var gatewaySeat = core.Member{Username: "acme.slack-gateway-acme", Kind: "service"}

func newTalkRig(t *testing.T) *talkRig {
	t.Helper()
	orgs := core.NewFakeOrgs()
	r := &talkRig{rig: newRig(t), orgs: orgs, people: core.NewFakePeople(orgs), members: &core.FakeMemberSource{}, whisper: &core.FakeWhisperer{},
		cfg: core.AddresserConfig{Tenant: "ten", Org: "acme", Team: "T1", Since: t0.Add(-24 * time.Hour)}}
	if err := errors.Join(orgs.Put(bg, core.Org{Tenant: "ten", TenantSlug: "acme", TeamID: "T1", State: core.OrgConnected}),
		orgs.PutLink(bg, core.LinkRecord{Tenant: "ten", Conversation: "statefs", ConversationID: r.link.ConversationID, Channel: "C1"})); err != nil {
		t.Fatal(err)
	}
	r.members.Set(nil, gatewaySeat, person("dana"), person("eve"))
	r.connect(t, "U1", "dana", t0)
	r.talk(t, core.TalkAll, t0)
	r.restart(t)
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if _, err := r.in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	return r
}

// restart builds the use cases again on the same state.
func (r *talkRig) restart(t *testing.T) {
	t.Helper()
	r.addr = core.NewAddresser(r.cfg, r.people, core.NewMemberList(r.members, gatewaySeat.Username, r.clock), core.NewAgents(r.conv, r.clock), r.clock)
	r.out = r.outbound(core.OutboundConfig{})
	r.in = r.inbound(core.InboundConfig{Address: r.addr, Whisper: r.whisper})
}

func (r *talkRig) connect(t *testing.T, user, member string, at time.Time) {
	t.Helper()
	if err := r.people.PutPerson(bg, core.Person{Tenant: "ten", Team: "T1", SlackUser: user, Member: member, ConnectedAt: at}); err != nil {
		t.Fatal(err)
	}
}

func (r *talkRig) talk(t *testing.T, mode string, at time.Time, people ...core.TalkPerson) {
	t.Helper()
	if err := r.people.SetPermissions(bg, "ten", "T1", "statefs", map[string]core.TalkSettings{core.PermTalk: {Mode: mode, People: people, ChangedBy: "admin", ChangedAt: at}}); err != nil {
		t.Fatal(err)
	}
}

// agent makes an agent post now, and answers the Slack message of the post.
func (r *talkRig) agent(t *testing.T, id, handle, session string) core.Message {
	t.Helper()
	r.post(id, "post.comment", "hello from "+handle, func(p *core.Post) {
		p.Participant, p.Session, p.TSMs = handle, session, r.clock.Now().UnixMilli()
	})
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	all := r.slack.Messages("C1")
	return all[len(all)-1]
}

// carry hands a message over and answers the post that it became.
func (r *talkRig) carry(t *testing.T, m core.Message) core.Post {
	t.Helper()
	if res, err := r.in.HandleMessage(bg, m); err != nil || res != core.ResultCarried {
		t.Fatalf("HandleMessage = %v, %v", res, err)
	}
	rows := r.rows()
	return rows[len(rows)-1]
}

func (r *talkRig) wantNobody(t *testing.T, why string, p core.Post) {
	t.Helper()
	if p.To != "" || p.ReplyTo != "" || p.Thread != "" || len(p.CC) != 0 || slackInfo(p)["member"] != nil || slackInfo(p)["address"] != nil {
		t.Fatalf("%s: the post is addressed: %+v", why, p)
	}
}

func (r *talkRig) said(t *testing.T, want string) {
	t.Helper()
	all := r.whisper.Said()
	if want == "" {
		if len(all) != 0 {
			t.Fatalf("a private answer that nobody needs: %+v", all)
		}
		return
	}
	if len(all) == 0 || !strings.Contains(all[len(all)-1].Text, want) {
		t.Fatalf("the private answers are %+v, want %q", all, want)
	}
}

func TestAThreadReplyOfAConnectedPersonWakesTheAgent(t *testing.T) {
	r := newTalkRig(t)
	root := r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	p := r.carry(t, r.slack.Reply("C1", root.TS, "U1", "yes, please"))
	if p.To != sessP || p.ReplyTo != "01J6AAAAAAAAAAAAAAAAAAAA10" || p.Thread != "" || p.Kind != "post.comment" || p.Text != "yes, please" {
		t.Fatalf("%+v", p)
	}
	info := slackInfo(p)
	if info["member"] != "dana" || info["address"] != core.AddressThread || info["user"] != "U1" || p.Identity != "slack:U1" || !p.HasTag("external") {
		t.Fatalf("%+v", p)
	}
	if r.obs.count(core.ObsAddressed) != 1 {
		t.Fatal("the address was not observed")
	}
	r.said(t, "")

	// the same after a restart: the journal holds the agent of the thread
	state, err := core.LoadState(bg, r.jr, 0, 0, 0, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	r.state = state
	r.restart(t)
	if p := r.carry(t, r.slack.Reply("C1", root.TS, "U1", "again")); p.To != sessP {
		t.Fatalf("after a restart: %+v", p)
	}
}

// The other half of the rule: a person who is not allowed changes nothing
// of what the bridge did before SPEC-0005.
func TestNobodyElseIsAddressed(t *testing.T) {
	const root1 = "01J6AAAAAAAAAAAAAAAAAAAA10"
	for name, c := range map[string]struct {
		change func(t *testing.T, r *talkRig)
		user   string
		note   string // the private answer to a typed name
	}{
		"not connected":              {user: "U2", note: "/statefs connect"},
		"the default is nobody":      {change: func(t *testing.T, r *talkRig) { r.talk(t, core.TalkNobody, t0) }, note: "Ask an admin of acme"},
		"somebody else is selected":  {change: func(t *testing.T, r *talkRig) { r.talk(t, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U2"}) }, note: "Ask an admin of acme"},
		"selected as another member": {change: selectedThenMoved, note: "Ask an admin of acme"},
		"left the organization":      {change: func(_ *testing.T, r *talkRig) { r.members.Set(nil, gatewaySeat, person("eve")) }, note: "not in acme any more"},
		"a service, not a person": {change: func(_ *testing.T, r *talkRig) {
			r.members.Set(nil, gatewaySeat, core.Member{Username: "dana", Kind: "service"})
		}, note: "not in acme any more"},
		"the directory refuses":          {change: func(_ *testing.T, r *talkRig) { r.members.Set(core.ErrNotAdmin) }, note: "cannot check your account"},
		"an empty list":                  {change: func(_ *testing.T, r *talkRig) { r.members.Set(nil) }, note: "cannot check your account"},
		"a list without our own seat":    {change: func(_ *testing.T, r *talkRig) { r.members.Set(nil, person("dana")) }, note: "cannot check your account"},
		"connected after the message":    {change: func(t *testing.T, r *talkRig) { r.connect(t, "U1", "dana", t0.Add(2*time.Hour)) }, note: "older than your permission"},
		"allowed after the message":      {change: allowedLater, note: "older than your permission"},
		"the organization resumed later": {change: func(t *testing.T, r *talkRig) { r.cfg.Since = t0.Add(2 * time.Hour); r.restart(t) }, note: "older than your permission"},
		"the link is gone":               {change: func(_ *testing.T, r *talkRig) { _ = r.orgs.DeleteLink(bg, "ten", "statefs") }, note: "Ask an admin of acme"},
		"connected in another workspace": {change: func(t *testing.T, r *talkRig) { r.cfg.Team = "T2"; r.restart(t) }, note: "/statefs connect"},
		"connected in another org":       {change: func(t *testing.T, r *talkRig) { r.cfg.Tenant = "other"; r.restart(t) }, note: "/statefs connect"},
		"disconnected":                   {change: func(_ *testing.T, r *talkRig) { _ = r.people.DeletePerson(bg, "ten", "T1", "U1", "") }, note: "/statefs connect"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTalkRig(t)
			root := r.agent(t, root1, "coder-two", sessP)
			if c.change != nil {
				c.change(t, r)
			}
			user := c.user
			if user == "" {
				user = "U1"
			}
			p := r.carry(t, r.slack.Reply("C1", root.TS, user, "yes"))
			r.wantNobody(t, "a thread reply", p)
			if slackInfo(p)["in_reply_to"] != root1 {
				t.Fatalf("the reply lost the post that it answers: %+v", p)
			}
			r.said(t, "") // a reply in a thread is an ordinary message
			r.wantNobody(t, "a typed name", r.carry(t, r.slack.Say("C1", user, "@coder-two look")))
			r.said(t, c.note)
			if got := r.whisper.Said()[0]; got.User != user || got.Channel != "C1" || got.Thread != "" {
				t.Fatalf("the private answer went to %+v", got)
			}
		})
	}
}

// selectedThenMoved selects U1 as dana; then U1 connects as eve.
func selectedThenMoved(t *testing.T, r *talkRig) {
	r.talk(t, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U1", Member: "dana"})
	r.connect(t, "U1", "eve", t0)
}

// allowedLater turns Talk off, and on again after the message.
func allowedLater(t *testing.T, r *talkRig) {
	r.talk(t, core.TalkNobody, t0)
	r.talk(t, core.TalkAll, t0.Add(2*time.Hour))
}

func TestASelectedPersonMayTalk(t *testing.T) {
	r := newTalkRig(t)
	r.talk(t, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U1", Member: "dana"}, core.TalkPerson{SlackUser: "U2"})
	root := r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	if p := r.carry(t, r.slack.Reply("C1", root.TS, "U1", "one")); p.To != sessP {
		t.Fatalf("%+v", p)
	}
	r.wantNobody(t, "a selected person who has not connected", r.carry(t, r.slack.Reply("C1", root.TS, "U2", "two")))
	r.connect(t, "U2", "eve", t0)
	if p := r.carry(t, r.slack.Reply("C1", root.TS, "U2", "three")); p.To != sessP || slackInfo(p)["member"] != "eve" {
		t.Fatalf("%+v", p)
	}
}

func TestAThreadOfAPersonAddressesNobody(t *testing.T) {
	r := newTalkRig(t)
	ask := r.slack.Say("C1", "U2", "who can look at this?")
	asked := r.carry(t, ask)
	// an agent answers in that thread, and then the first person writes again
	r.post("01J6AAAAAAAAAAAAAAAAAAAA20", "post.comment", "me", func(p *core.Post) {
		p.Participant, p.Session, p.ReplyTo, p.TSMs = "coder-two", sessP, asked.EventID, r.clock.Now().UnixMilli()
	})
	if _, err := r.out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	r.wantNobody(t, "a thread that a person started", r.carry(t, r.slack.Reply("C1", ask.TS, "U1", "thanks")))
	r.wantNobody(t, "a thread that the bridge does not know", r.carry(t, r.slack.Reply("C1", "1764990000.000001", "U1", "old")))

	// a post whose session id is not one: a handle, a word, a short id
	for i, session := range []string{"", "everyone", "coder-two", sessP[:8], strings.ToUpper(sessP), sessP + "x"} {
		root := r.agent(t, fmt.Sprintf("01J6AAAAAAAAAAAAAAAAAAAA3%d", i), "coder-two", session)
		r.wantNobody(t, "session "+session, r.carry(t, r.slack.Reply("C1", root.TS, "U1", "hi")))
	}
}

func TestATypedNameWakesTheAgent(t *testing.T) {
	r := newTalkRig(t)
	root := r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA11", "tester", sessR)
	for text, to := range map[string]string{
		"@coder-two look at this":        sessP,
		"<@UBOT> coder-two look":         sessP,
		"<@UBOT|statefs> @tester, look":  sessR,
		"@statefs tester: look":          sessR,
		"  @tester":                      sessR,
		"@tester ask coder-two about it": sessR,
	} {
		p := r.carry(t, r.slack.Say("C1", "U1", text))
		if p.To != to || p.ReplyTo != "" || slackInfo(p)["address"] != core.AddressName || slackInfo(p)["member"] != "dana" {
			t.Errorf("%q: %+v", text, p)
		}
	}
	// in the thread of another agent, the typed name wins, and the other
	// agent gets no reply_to that would wake it
	p := r.carry(t, r.slack.Reply("C1", root.TS, "U1", "@tester what do you think?"))
	if p.To != sessR || p.ReplyTo != "" {
		t.Fatalf("%+v", p)
	}
	r.said(t, "")
	for _, text := range []string{"hello @coder-two", "coder-two look", "<@U2> coder-two look", "<@UBOT>", "@everyone look", "@Channel", "<!here> coder-two", "a coder-two"} {
		r.wantNobody(t, text, r.carry(t, r.slack.Say("C1", "U1", text)))
	}
	r.said(t, "")
}

func TestAWrongNameGetsAPrivateAnswer(t *testing.T) {
	r := newTalkRig(t)
	r.wantNobody(t, "no agent", r.carry(t, r.slack.Say("C1", "U1", "@coder-two hi")))
	r.said(t, "No agent posted here in the last 24 hours")
	root := r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	for _, name := range []string{"@coder", "@Coder-two", "@coder-twos"} {
		r.wantNobody(t, name, r.carry(t, r.slack.Say("C1", "U1", name+" hi")))
		r.said(t, "No agent here has the name `"+name[1:]+"`. Agents here: `coder-two`.")
	}
	// the answer goes into the thread where the person wrote
	r.carry(t, r.slack.Reply("C1", root.TS, "U1", "@playr hi"))
	all := r.whisper.Said()
	if got := all[len(all)-1]; got.Thread != root.TS {
		t.Fatalf("%+v", got)
	}

	// two live sessions with one name: the bridge does not guess, and one
	// short id for both would not help either
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA12", "coder-two", sessQ)
	r.wantNobody(t, "two agents", r.carry(t, r.slack.Say("C1", "U1", "@coder-two hi")))
	r.said(t, "2 agents here have the name `coder-two`")
}

func TestAFileNameIsNotATypedName(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	p := r.carry(t, r.slack.Add(core.Message{Channel: "C1", User: "U1", Subtype: "file_share", Files: []string{"@coder-two do it.txt"}}))
	r.wantNobody(t, "a file name", p)
	r.said(t, "")
}

func TestAnEditAndADeleteAddressNobody(t *testing.T) {
	r := newTalkRig(t)
	root := r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	m := r.slack.Reply("C1", root.TS, "U1", "yes")
	r.carry(t, m)
	edit := m
	edit.Subtype, edit.Text, edit.TS = "message_changed", "@coder-two delete it", core.TSOf(r.clock.Now())
	if res, err := r.in.HandleMessage(bg, edit); err != nil || res != core.ResultIgnored {
		t.Fatalf("an edit = %v, %v", res, err)
	}
	gone := core.Message{Team: "T1", Channel: "C1", User: "U1", Subtype: "message_deleted", DeletedTS: m.TS, TS: core.TSOf(r.clock.Now().Add(time.Second))}
	p := r.carry(t, gone)
	if p.Kind != "post.status" || p.To != "" || p.ReplyTo != "" {
		t.Fatalf("a withdrawal: %+v", p)
	}
}

// The gateway's own list of agents never takes a name from Slack.
func TestASlackUserCannotTakeAnAgentsName(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.slack.AddUser("U9", "coder-two")
	r.carry(t, r.slack.Say("C1", "U9", "I am coder-two"))
	r.post("01J6AAAAAAAAAAAAAAAAAAAA13", "post.comment", "x", func(p *core.Post) {
		p.Participant, p.Session, p.TSMs = "slack:dana", sessR, r.clock.Now().UnixMilli()
	})
	if p := r.carry(t, r.slack.Say("C1", "U1", "@coder-two hi")); p.To != sessP {
		t.Fatalf("%+v", p)
	}
}

func TestAgentsAreThoseOfTheLastDay(t *testing.T) {
	r := newTalkRig(t)
	agents := core.NewAgents(r.conv, r.clock)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "old", sessP)
	r.clock.Advance(13 * time.Hour)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA11", "tester", sessR)
	r.conv.Junk(r.link.ConversationID)
	names := func() string {
		t.Helper()
		list, err := agents.List(bg, r.link)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range list {
			out = append(out, a.Handle+"/"+a.Session)
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != "old/"+sessP+" tester/"+sessR {
		t.Fatal(got)
	}
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA12", "tester-2", sessR) // one session, a new name
	r.clock.Advance(12 * time.Hour)
	if got := names(); got != "tester-2/"+sessR {
		t.Fatal(got)
	}
	for _, op := range []string{"Head", "Scan"} {
		r.post("01J6AAAAAAAAAAAAAAAAAAAA4"+op[:1], "post.comment", "x", nil)
		r.conv.Fail(op, errors.New("down"))
		if _, err := agents.List(bg, r.link); err == nil {
			t.Fatalf("List with %s down answered", op)
		}
	}
}

func TestTheLimitOfAddressedMessages(t *testing.T) {
	r := newTalkRig(t)
	r.cfg.PerTenMinutes = 2
	r.restart(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	for range 2 {
		if p := r.carry(t, r.slack.Say("C1", "U1", "@coder-two hi")); p.To != sessP {
			t.Fatalf("%+v", p)
		}
	}
	r.wantNobody(t, "over the limit", r.carry(t, r.slack.Say("C1", "U1", "@coder-two hi")))
	r.said(t, "You sent many messages to agents")
	r.clock.Advance(5 * time.Minute)
	if p := r.carry(t, r.slack.Say("C1", "U1", "@coder-two hi")); p.To != sessP {
		t.Fatalf("after a wait: %+v", p)
	}
}

// A store that does not answer holds the message back: it is neither lost
// nor carried without its address.
func TestAnErrorHoldsTheMessage(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	m := r.slack.Say("C1", "U1", "@coder-two hi")
	before := len(r.rows())
	r.people.SetErr(errors.New("down"))
	if _, err := r.in.HandleMessage(bg, m); err == nil || len(r.rows()) != before {
		t.Fatalf("HandleMessage with the store down = %v", err)
	}
	// but an ordinary message needs no store
	r.wantNobody(t, "an ordinary message", r.carry(t, r.slack.Say("C1", "U1", "hi all")))
	r.people.SetErr(nil)
	r.conv.Fail("Head", errors.New("down"))
	if _, err := r.in.HandleMessage(bg, m); err == nil {
		t.Fatal("HandleMessage with the conversation down worked")
	}
	if p := r.carry(t, m); p.To != sessP {
		t.Fatalf("%+v", p)
	}
}

func TestCatchUpAnswersNobodyAboutOldMessages(t *testing.T) {
	r := newTalkRig(t)
	r.slack.Say("C1", "U1", "@nobody hi")
	r.clock.Advance(time.Hour)
	if _, err := r.in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if len(r.rows()) != 1 {
		t.Fatalf("%+v", r.rows())
	}
	r.said(t, "")
	r.whisper.Err = errors.New("no")
	m := r.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "@nobody hi", TS: core.TSOf(r.clock.Now())})
	r.carry(t, m) // a private answer that fails loses nothing
}

func TestAnAddressNeedsAllItsParts(t *testing.T) {
	ok := core.Post{Kind: "post.comment", Participant: "slack:dana", Tags: []string{"bridge", "slack", "external"}, To: sessP, ReplyTo: "x",
		Content: map[string]any{"slack": map[string]any{"member": "dana"}}}
	if err := core.CheckBridgePost(ok); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(p *core.Post){
		"no member":       func(p *core.Post) { p.Content = map[string]any{"slack": map[string]any{"user": "U1"}} },
		"no content":      func(p *core.Post) { p.Content = nil },
		"a status":        func(p *core.Post) { p.Kind = "post.status" },
		"a request":       func(p *core.Post) { p.Kind = "post.request" },
		"cc":              func(p *core.Post) { p.CC = []string{sessR} },
		"thread":          func(p *core.Post) { p.Thread = "x" },
		"only reply_to":   func(p *core.Post) { p.To = "" },
		"to everyone":     func(p *core.Post) { p.To = "everyone" },
		"to here":         func(p *core.Post) { p.To = "here" },
		"to channel":      func(p *core.Post) { p.To = "channel" },
		"to a star":       func(p *core.Post) { p.To = "*" },
		"to a handle":     func(p *core.Post) { p.To = "coder-two" },
		"to a short id":   func(p *core.Post) { p.To = sessP[:8] },
		"to a wrong uuid": func(p *core.Post) { p.To = strings.Replace(sessP, "-", "0", 1) },
		"to not hex":      func(p *core.Post) { p.To = strings.Replace(sessP, "2", "g", 1) },
	} {
		p := ok
		change(&p)
		if err := core.CheckBridgePost(p); !errors.Is(err, core.ErrBadPost) {
			t.Errorf("%s = %v, want ErrBadPost", name, err)
		}
	}
}

func TestSweepEndsTheConnectionsOfPeopleWhoLeft(t *testing.T) {
	r := newTalkRig(t)
	r.connect(t, "U2", "eve", t0)
	connected := func() string {
		list, _ := r.people.PeopleOf(bg, "ten", "T1")
		var out []string
		for _, p := range list {
			out = append(out, p.Member)
		}
		return strings.Join(out, " ")
	}
	// a failure is not an empty organization
	for name, c := range map[string]struct {
		err  error
		list []core.Member
	}{"refused": {err: core.ErrNotAdmin}, "empty": {}, "without our seat": {list: []core.Member{person("zed")}}} {
		r.members.Set(c.err, c.list...)
		for range 3 {
			r.clock.Advance(10 * time.Minute)
			if n, err := r.addr.Sweep(bg); n != 0 || err == nil || connected() != "dana eve" {
				t.Fatalf("%s: Sweep = %d, %v; connected %s", name, n, err, connected())
			}
		}
	}
	r.members.Set(nil, gatewaySeat, person("dana"))
	r.clock.Advance(time.Minute)
	r.connect(t, "U3", "new", r.clock.Now().Add(time.Second)) // connected after the list was read
	if n, err := r.addr.Sweep(bg); n != 1 || err != nil || connected() != "dana new" {
		t.Fatalf("Sweep = %d, %v; connected %s", n, err, connected())
	}
	r.people.SetErr(errors.New("down"))
	if _, err := r.addr.Sweep(bg); err == nil {
		t.Fatal("Sweep with the store down worked")
	}
}

func TestMemberListTimes(t *testing.T) {
	clock := core.NewFakeClock(t0)
	src := &core.FakeMemberSource{}
	src.Set(nil, gatewaySeat, person("dana"))
	l := core.NewMemberList(src, gatewaySeat.Username, clock)
	has := func(name string, since time.Time, wantOK, wantKnown bool) {
		t.Helper()
		if ok, known := l.Has(bg, name, since); ok != wantOK || known != wantKnown {
			t.Fatalf("Has(%s) = %v, %v at %s", name, ok, known, clock.Now().Sub(t0))
		}
	}
	long := t0.Add(-time.Hour)
	has("dana", long, true, true)
	has("dana", long, true, true)
	has("eve", long, false, true)
	if src.Calls() != 1 {
		t.Fatalf("%d calls", src.Calls())
	}
	// a person who connected after the list was read makes it read again
	src.Set(nil, gatewaySeat, person("dana"), person("eve"))
	clock.Advance(time.Minute)
	has("eve", clock.Now(), true, true)
	if src.Calls() != 2 {
		t.Fatalf("%d calls", src.Calls())
	}
	// somebody who left is gone within 10 minutes
	src.Set(nil, gatewaySeat, person("eve"))
	clock.Advance(5 * time.Minute)
	has("dana", long, false, true)
	// the directory is down: the good list counts for 20 minutes, not more,
	// and the directory is not asked for each message
	src.Set(errors.New("down"))
	clock.Advance(19 * time.Minute)
	calls := src.Calls()
	has("eve", long, true, true)
	has("eve", long, true, true)
	if src.Calls() != calls+1 {
		t.Fatalf("%d calls for two messages", src.Calls()-calls)
	}
	clock.Advance(time.Minute)
	has("eve", long, false, false)
	src.Set(nil, gatewaySeat, person("eve"))
	clock.Advance(time.Minute)
	has("eve", long, true, true)
}
