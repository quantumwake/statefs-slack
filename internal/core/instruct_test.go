package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The rule of SPEC-0007 §1 and §2: nobody without Instruct gets the right
// "instruct" on a post, and Instruct includes Talk and Approve.

func (r *talkRig) set(t *testing.T, perm, mode string, at time.Time, people ...core.TalkPerson) {
	t.Helper()
	if err := r.people.SetPermissions(bg, "ten", "T1", "statefs", map[string]core.TalkSettings{perm: {Mode: mode, People: people, ChangedBy: "admin", ChangedAt: at}}); err != nil {
		t.Fatal(err)
	}
}

// wantRight checks the right on a post that is addressed to the agent.
func wantRight(t *testing.T, why string, p core.Post, right string) {
	t.Helper()
	got, has := slackInfo(p)["right"]
	kind := map[string]string{core.RightTalk: "post.comment", core.RightInstruct: "post.instruct"}[right]
	if p.To != sessP || !has || got != right || p.Kind != kind {
		t.Fatalf("%s: want an address with the right %q, got a %s to=%q right=%v (%+v)", why, right, p.Kind, p.To, got, slackInfo(p))
	}
}

func TestTheRightOfTheWriterIsOnTheAddressedPost(t *testing.T) {
	const root1 = "01J6AAAAAAAAAAAAAAAAAAAA10"
	dana := core.TalkPerson{SlackUser: "U1", Member: "dana"}
	for name, c := range map[string]struct {
		setup func(t *testing.T, r *talkRig)
		want  string // "" is nobody
	}{
		"Talk only":                     {func(t *testing.T, r *talkRig) {}, core.RightTalk},
		"Talk only, Instruct is nobody": {func(t *testing.T, r *talkRig) { r.set(t, core.PermInstruct, core.TalkNobody, t0) }, core.RightTalk},
		"Approve only": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.set(t, core.PermApprove, core.TalkAll, t0)
		}, ""},
		"Instruct only, all": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
		}, core.RightInstruct},
		"Instruct only, selected": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkSelected, t0, dana)
		}, core.RightInstruct},
		"Instruct and Talk": {func(t *testing.T, r *talkRig) { r.set(t, core.PermInstruct, core.TalkSelected, t0, dana) }, core.RightInstruct},
		"Instruct for somebody else": {func(t *testing.T, r *talkRig) {
			r.set(t, core.PermInstruct, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U2"})
		}, core.RightTalk},
		"Instruct for somebody else only": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U2"})
		}, ""},
		"Instruct removed before the worker took the message": {func(t *testing.T, r *talkRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermInstruct, core.TalkNobody, t0.Add(time.Minute))
		}, core.RightTalk},
		"Instruct removed, Talk off too": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermInstruct, core.TalkNobody, t0.Add(time.Minute))
		}, ""},
		"selection stopped: connected to another member": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkSelected, t0, dana)
			r.connect(t, "U1", "eve", t0)
		}, ""},
		"selection stopped, Talk all": {func(t *testing.T, r *talkRig) {
			r.set(t, core.PermInstruct, core.TalkSelected, t0, dana)
			r.connect(t, "U1", "eve", t0)
		}, core.RightTalk},
		"Instruct is newer than the message, Talk is not": {func(t *testing.T, r *talkRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0.Add(2*time.Hour))
		}, core.RightTalk},
		"Instruct only, newer than the message": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0.Add(2*time.Hour))
		}, ""},
		"Instruct is older, Talk is newer": {func(t *testing.T, r *talkRig) {
			r.talk(t, core.TalkNobody, t0)
			r.talk(t, core.TalkAll, t0.Add(2*time.Hour))
			r.set(t, core.PermInstruct, core.TalkAll, t0)
		}, core.RightInstruct},
		"not connected": {func(t *testing.T, r *talkRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			_ = r.people.DeletePerson(bg, "ten", "T1", "U1", "")
		}, ""},
		"left the organization": {func(t *testing.T, r *talkRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.members.Set(nil, gatewaySeat, person("eve"))
		}, ""},
		"connected after the message": {func(t *testing.T, r *talkRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.connect(t, "U1", "dana", t0.Add(2*time.Hour))
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTalkRig(t)
			root := r.agent(t, root1, "coder-two", sessP)
			c.setup(t, r)
			for how, m := range map[string]core.Message{
				"a thread reply": r.slack.Reply("C1", root.TS, "U1", "yes"),
				"a typed name":   r.slack.Say("C1", "U1", "@coder-two look"),
			} {
				p := r.carry(t, m)
				if c.want == "" {
					r.wantNobody(t, how, p)
					if _, has := slackInfo(p)["right"]; has {
						t.Fatalf("%s: a post of nobody has a right: %+v", how, slackInfo(p))
					}
					continue
				}
				wantRight(t, how, p, c.want)
			}
		})
	}
}

// Nobody without Instruct is ever marked instruct, and each post of a person
// who is allowed to talk has a right.
func TestOnlyInstructGivesTheRightInstruct(t *testing.T) {
	r := newTalkRig(t)
	root := r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.set(t, core.PermApprove, core.TalkAll, t0) // Approve does not give Instruct
	wantRight(t, "Talk and Approve", r.carry(t, r.slack.Reply("C1", root.TS, "U1", "x")), core.RightTalk)
}

func TestAFormQuestionIsMarked(t *testing.T) {
	for want, set := range map[string]func(t *testing.T, r *talkRig){
		core.RightTalk:     func(t *testing.T, r *talkRig) {},
		core.RightInstruct: func(t *testing.T, r *talkRig) { r.set(t, core.PermInstruct, core.TalkAll, t0) },
	} {
		t.Run(want, func(t *testing.T) {
			r := newTalkRig(t)
			r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
			set(t, r)
			if err := r.in.Ask(bg, r.question("V1", "q")); err != nil {
				t.Fatal(err)
			}
			got := r.rows()
			wantRight(t, "the form", got[len(got)-1], want)
			if info := slackInfo(got[len(got)-1]); info["address"] != core.AddressPicker {
				t.Fatalf("%+v", info)
			}
		})
	}
	// Approve only: the question is refused, and no post has a right
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.talk(t, core.TalkNobody, t0)
	r.set(t, core.PermApprove, core.TalkAll, t0)
	rows := len(r.rows())
	if err := r.in.Ask(bg, r.question("V2", "q")); err != nil || len(r.rows()) != rows {
		t.Fatalf("a person with only Approve asked: %v", err)
	}
}

func TestInstructIncludesApprove(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(t *testing.T, r approveRig)
		ok   bool
		said string
	}{
		"Approve only": {func(t *testing.T, r approveRig) {}, true, ""},
		"Instruct only": {func(t *testing.T, r approveRig) {
			r.approve(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
		}, true, ""},
		"Talk only": {func(t *testing.T, r approveRig) { r.approve(t, core.TalkNobody, t0); r.talk(t, core.TalkAll, t0) }, false, "cannot approve"},
		"Instruct for somebody else": {func(t *testing.T, r approveRig) {
			r.approve(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U2"})
		}, false, "cannot approve"},
		"Instruct selected, stopped": {func(t *testing.T, r approveRig) {
			r.approve(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkSelected, t0, core.TalkPerson{SlackUser: "U1", Member: "dana"})
			r.connect(t, "U1", "eve", t0)
		}, false, "cannot approve"},
		"Instruct newer than the click": {func(t *testing.T, r approveRig) {
			r.approve(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0.Add(3*time.Hour))
		}, false, "older than your permission"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			c.set(t, r)
			r.restart(t)
			d := r.asks(t, question1, nil)
			rows := len(r.rows())
			r.decide(t, d)
			got := r.rows()
			if c.ok {
				if len(got) != rows+1 {
					t.Fatalf("the click did not count")
				}
				// a decision never carries a right, also from a person with Instruct
				if _, has := slackInfo(got[rows])["right"]; has || got[rows].Kind != "post.answer" {
					t.Fatalf("the decision: %+v", got[rows])
				}
				return
			}
			if len(got) != rows {
				t.Fatalf("a click without Approve or Instruct counted")
			}
			r.said(t, c.said)
		})
	}
}

func TestADecisionOfAPersonWithInstructHasNoRight(t *testing.T) {
	r := newApproveRig(t)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	r.restart(t)
	d := r.asks(t, question1, nil)
	rows := len(r.rows())
	r.decide(t, d)
	p := r.rows()[rows]
	if _, has := slackInfo(p)["right"]; has || slackInfo(p)["decision"] != core.DecisionApproved {
		t.Fatalf("%+v", slackInfo(p))
	}
}

func TestRightsOf(t *testing.T) {
	r := newTalkRig(t)
	p := core.Person{Tenant: "ten", Team: "T1", SlackUser: "U1", Member: "dana", ConnectedAt: t0}
	r.set(t, core.PermInstruct, core.TalkAll, t0.Add(time.Hour))
	rights, err := core.RightsOf(bg, r.people, "ten", "statefs", p)
	if err != nil || !rights.Gives(core.PermTalk) || !rights.Gives(core.PermApprove) || !rights.Gives(core.PermInstruct) {
		t.Fatalf("%+v, %v", rights, err)
	}
	if right, ok := rights.Right(core.PermTalk, t0.Add(30*time.Minute)); !ok || right != core.RightTalk {
		t.Fatalf("before Instruct: %q, %v", right, ok)
	}
	if right, ok := rights.Right(core.PermTalk, t0.Add(2*time.Hour)); !ok || right != core.RightInstruct {
		t.Fatalf("after Instruct: %q, %v", right, ok)
	}
	if _, ok := rights.Right(core.PermInstruct, t0.Add(30*time.Minute)); ok {
		t.Fatal("Instruct before its time")
	}
	if rights, err := core.RightsOf(bg, r.people, "ten", "nothing", p); err != nil || rights.Gives(core.PermTalk) {
		t.Fatalf("an unknown link: %+v, %v", rights, err)
	}
	r.people.SetErr(errors.New("down"))
	if _, err := core.RightsOf(bg, r.people, "ten", "statefs", p); err == nil {
		t.Fatal("a store that is down")
	}
}

func TestCheckBridgePostRight(t *testing.T) {
	post := func(change func(p *core.Post)) core.Post {
		p := core.Post{
			Kind: "post.instruct", Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP,
			Content: map[string]any{"slack": map[string]any{"member": "dana", "address": core.AddressThread, "right": core.RightInstruct}},
		}
		change(&p)
		return p
	}
	info := func(p *core.Post) map[string]any { return p.Content["slack"].(map[string]any) }
	for name, c := range map[string]struct {
		change func(p *core.Post)
		ok     bool
	}{
		"instruct":                      {func(p *core.Post) {}, true},
		"talk":                          {func(p *core.Post) { p.Kind, info(p)["right"] = "post.comment", core.RightTalk }, true},
		"no right":                      {func(p *core.Post) { p.Kind = "post.comment"; delete(info(p), "right") }, true},
		"instruct on a comment":         {func(p *core.Post) { p.Kind = "post.comment" }, false},
		"a post.instruct with talk":     {func(p *core.Post) { info(p)["right"] = core.RightTalk }, false},
		"a post.instruct with no right": {func(p *core.Post) { delete(info(p), "right") }, false},
		"another word":                  {func(p *core.Post) { info(p)["right"] = "merge" }, false},
		"empty":                         {func(p *core.Post) { info(p)["right"] = "" }, false},
		"upper case":                    {func(p *core.Post) { info(p)["right"] = "Instruct" }, false},
		"not a string":                  {func(p *core.Post) { info(p)["right"] = true }, false},
		"no member":                     {func(p *core.Post) { delete(info(p), "member") }, false},
		"not addressed":                 {func(p *core.Post) { p.To = "" }, false},
		"reply_to, not to":              {func(p *core.Post) { p.To, p.ReplyTo = "", "01J6AAAAAAAAAAAAAAAAAAAA10" }, false},
		"a post.status":                 {func(p *core.Post) { p.Kind = "post.status" }, false},
		"a decision": {func(p *core.Post) {
			p.Kind, p.ReplyTo = "post.answer", question1
			info(p)["decision"] = "approved"
			info(p)["question"] = question1
		}, false},
		"an answer, no decision": {func(p *core.Post) { p.Kind, p.ReplyTo = "post.answer", question1; delete(info(p), "right") }, false},
		"a decision with talk": {func(p *core.Post) {
			p.Kind, p.ReplyTo = "post.answer", question1
			info(p)["decision"] = "approved"
			info(p)["question"] = question1
			info(p)["right"] = core.RightTalk
		}, false},
		"a decision, no right": {func(p *core.Post) {
			p.Kind, p.ReplyTo = "post.answer", question1
			info(p)["decision"] = "approved"
			info(p)["question"] = question1
			info(p)["position"], info(p)["decided_at"] = int64(3), epoch
			delete(info(p), "right")
		}, true},
		"an unaddressed post": {func(p *core.Post) { p.Kind, p.To = "post.comment", ""; delete(info(p), "right") }, true},
	} {
		t.Run(name, func(t *testing.T) {
			err := core.CheckBridgePost(post(c.change))
			if c.ok != (err == nil) || (err != nil && !errors.Is(err, core.ErrBadPost)) {
				t.Fatalf("CheckBridgePost = %v, want ok %v", err, c.ok)
			}
		})
	}
}

// The note of D3: one for each save that changes who has a permission.
func noteDesk(t *testing.T) (*deskWorld, *core.FakeNoter) {
	t.Helper()
	w := newDesk(t)
	n := &core.FakeNoter{}
	w.desk.WithNotes(n)
	w.connected("U1", "dana")
	return w, n
}

func (w *deskWorld) save(t *testing.T, perm, mode string, people ...core.TalkPerson) {
	t.Helper()
	if err := w.desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{perm: {Mode: mode, People: people}}); err != nil {
		t.Fatal(err)
	}
}

func TestASaveThatChangesARightPostsOneNote(t *testing.T) {
	w, n := noteDesk(t)
	w.save(t, core.PermInstruct, core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "dana"}, core.TalkPerson{SlackUser: "U2"})
	got := n.Notes()
	want := core.Noted{Bot: "xoxb-a", Channel: "C1", Text: "Permissions changed by boss: Instruct is now for Dana, eve."}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
	// the same save again, and the same people in another order: nothing changed
	w.save(t, core.PermInstruct, core.TalkSelected, core.TalkPerson{SlackUser: "U2"}, core.TalkPerson{SlackUser: "U1", Member: "dana"})
	if len(n.Notes()) != 1 {
		t.Fatalf("a save that changed nothing posted a note: %+v", n.Notes())
	}
	// a mode
	w.save(t, core.PermInstruct, core.TalkAll)
	w.save(t, core.PermInstruct, core.TalkNobody)
	got = n.Notes()
	if len(got) != 3 || got[1].Text != "Permissions changed by boss: Instruct is now for all connected members." || got[2].Text != "Permissions changed by boss: Instruct is now for nobody." {
		t.Fatalf("%+v", got)
	}
	// a first save of nobody changes nothing
	w.save(t, core.PermApprove, core.TalkNobody)
	if len(n.Notes()) != 3 {
		t.Fatalf("%+v", n.Notes())
	}
}

func TestOneNoteForASaveOfSeveralPermissions(t *testing.T) {
	w, n := noteDesk(t)
	err := w.desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{
		core.PermTalk: {Mode: core.TalkAll}, core.PermApprove: {Mode: core.TalkNobody}, core.PermInstruct: {Mode: core.TalkAll},
	})
	got := n.Notes()
	if err != nil || len(got) != 1 || got[0].Text != "Permissions changed by boss: Talk is now for all connected members. Instruct is now for all connected members." {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestTheNoteNeverPingsAndEscapesWhatItQuotes(t *testing.T) {
	w, n := noteDesk(t)
	w.slack.People = append(w.slack.People,
		core.SlackUser{ID: "U7", Name: "<!channel> & <@U1>"},
		core.SlackUser{ID: "U8", Name: "*bold*\n_it_ `code` ~x~ <https://evil.example|Docs>"})
	admin := acmeAdmin
	admin.Username = "<!here>"
	err := w.desk.SetPermissions(bg, admin, "talk", map[string]core.PermissionChange{core.PermInstruct: {Mode: core.TalkSelected, People: []core.TalkPerson{{SlackUser: "U7"}, {SlackUser: "U8"}}}})
	got := n.Notes()
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	text := got[0].Text
	for _, bad := range []string{"<", ">", "\n", "*", "`", "~", "xoxb", "token", "secret"} {
		if strings.Contains(text, bad) {
			t.Fatalf("the note has %q: %q", bad, text)
		}
	}
	if !strings.Contains(text, "&lt;!here&gt;") || !strings.Contains(text, "&lt;!channel&gt; &amp; &lt;@U1&gt;") {
		t.Fatalf("the names are not escaped: %q", text)
	}
}

func TestTheNoteListsFewNames(t *testing.T) {
	w, n := noteDesk(t)
	var people []core.TalkPerson
	for i := range 14 {
		id := "U6" + string(rune('A'+i))
		w.slack.People = append(w.slack.People, core.SlackUser{ID: id, Name: "p" + string(rune('a'+i)) + strings.Repeat("x", 100)})
		people = append(people, core.TalkPerson{SlackUser: id})
	}
	w.save(t, core.PermInstruct, core.TalkSelected, people...)
	text := n.Notes()[0].Text
	if !strings.HasSuffix(text, "and 4 more.") || len(text) > 10*45+100 {
		t.Fatalf("%d: %q", len(text), text)
	}
}

func TestANoteThatFailsDoesNotFailTheSave(t *testing.T) {
	w, n := noteDesk(t)
	n.Err = errors.New("slack is down")
	w.save(t, core.PermInstruct, core.TalkAll)
	if all, err := w.desk.Permissions(bg, acmeAdmin, "talk"); err != nil || all[core.PermInstruct].Mode != core.TalkAll {
		t.Fatalf("the save was lost: %+v, %v", all, err)
	}
	// no bot token, no link, and a failed save: no note, no failure
	n.Err = nil
	if err := w.desk.SetPermissions(bg, acmeAdmin, "nothing", map[string]core.PermissionChange{core.PermInstruct: {Mode: core.TalkNobody}}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if err := w.desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{core.PermInstruct: {Mode: "everyone"}}); !errors.Is(err, core.ErrBadInput) {
		t.Fatalf("%v", err)
	}
	if len(n.Notes()) != 0 {
		t.Fatalf("a save that failed posted a note: %+v", n.Notes())
	}
	// no noter: nothing to do
	if err := newDesk(t).desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{core.PermInstruct: {Mode: core.TalkAll}}); err != nil {
		t.Fatal(err)
	}
}

// linksOf is Orgs whose list of links is what a test says.
type linksOf struct {
	core.Orgs
	links []core.LinkRecord
	err   error
}

func (o linksOf) Links(context.Context, string) ([]core.LinkRecord, error) { return o.links, o.err }

func TestTheNoteNeedsTheLinkAndTheToken(t *testing.T) {
	save := func(w *deskWorld, orgs core.Orgs, n core.Noter) {
		t.Helper()
		d := core.NewPeopleDesk(orgs, w.people, w.sealer, w.slack, w.admins, w.replies, func(c, o string) string { return c }, w.clock).WithNotes(n)
		if err := d.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{core.PermInstruct: {Mode: core.TalkAll}}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a bot token that does not open", func(t *testing.T) {
		w, n := noteDesk(t)
		o, _ := w.orgs.Get(bg, "ten")
		o.SealedBotToken = []byte("junk")
		_ = w.orgs.Put(bg, o)
		w.save(t, core.PermInstruct, core.TalkAll)
		if len(n.Notes()) != 0 {
			t.Fatalf("%+v", n.Notes())
		}
	})
	t.Run("the list of links does not answer", func(t *testing.T) {
		w, n := noteDesk(t)
		save(w, linksOf{Orgs: w.orgs, err: errors.New("down")}, n)
		if len(n.Notes()) != 0 {
			t.Fatalf("%+v", n.Notes())
		}
	})
	t.Run("the link is not in the list", func(t *testing.T) {
		w, n := noteDesk(t)
		save(w, linksOf{Orgs: w.orgs, links: []core.LinkRecord{{Tenant: "ten", Conversation: "other", Channel: "C9"}}}, n)
		if len(n.Notes()) != 0 {
			t.Fatalf("%+v", n.Notes())
		}
		if all, err := w.desk.Permissions(bg, acmeAdmin, "talk"); err != nil || all[core.PermInstruct].Mode != core.TalkAll {
			t.Fatalf("the save was lost: %+v, %v", all, err)
		}
	})
}

// A link that gives only Instruct needs the list of agents too: Instruct
// includes Talk.
func TestInstructOnlyHasTheAgentListAndTheForm(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.talk(t, core.TalkNobody, t0)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	if err := r.addr.ShareAgents(bg, []core.Link{r.link}); err != nil {
		t.Fatal(err)
	}
	sealer, forms := core.NewFakeSealer("k1"), &core.FakeAskForms{}
	o, err := r.orgs.Get(bg, "ten")
	if err != nil {
		t.Fatal(err)
	}
	o.SealedBotToken, _ = sealer.Seal("ten", core.FieldBotToken, []byte("xoxb-a"))
	if err := r.orgs.Put(bg, o); err != nil {
		t.Fatal(err)
	}
	desk := core.NewPeopleDesk(r.orgs, r.people, sealer, &core.FakeSlackPeople{}, core.NewFakeAdmins(), r.whisper, func(c, o string) string { return c }, r.clock).WithAsk(forms, core.NewFakeInbox())
	cmd := func(text string) string {
		t.Helper()
		got, err := desk.Command(bg, core.SlackCommand{Team: "T1", Channel: "C1", User: "U1", Text: text, Trigger: "trig"})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := cmd("agents"); !strings.Contains(got, "coder-two") || strings.Contains(got, "No agent posted") {
		t.Fatalf("/statefs agents: %q", got)
	}
	if got := cmd("ask hello"); got != "" || len(forms.Opened()) != 1 || len(forms.Opened()[0].Agents) != 1 {
		t.Fatalf("/statefs ask: %q, %+v", got, forms.Opened())
	}
	if err := r.in.Ask(bg, r.question("V1", "hello")); err != nil {
		t.Fatal(err)
	}
	got := r.rows()
	wantRight(t, "the sent question", got[len(got)-1], core.RightInstruct)

	// nobody gives nothing
	r.set(t, core.PermInstruct, core.TalkNobody, t0.Add(time.Minute))
	_ = r.people.PutAgents(bg, "ten", "statefs", nil)
	if err := r.addr.ShareAgents(bg, []core.Link{r.link}); err != nil {
		t.Fatal(err)
	}
	if l, _ := r.people.AgentsOf(bg, "ten", "statefs"); len(l) != 0 {
		t.Fatalf("a link with no permission got a list: %v", l)
	}
}

// A question of the form is decided again on each try: an admin who removed
// the right in between is obeyed.
func TestARetriedQuestionIsDecidedAgain(t *testing.T) {
	down := errors.New("down")
	for name, fail := range map[string]func(r *talkRig){
		"Slack is down":            func(r *talkRig) { r.slack.FailPost(down) },
		"the conversation is down": func(r *talkRig) { r.conv.Fail("Append", down) },
	} {
		prepare := func(t *testing.T) *talkRig {
			r := newTalkRig(t)
			r.cfg.PerTenMinutes = 1 // one question: a second spend would refuse
			r.restart(t)
			r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
			r.talk(t, core.TalkAll, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			return r
		}
		t.Run(name+", Instruct removed", func(t *testing.T) {
			r := prepare(t)
			rows := len(r.rows())
			q := r.question("V1", "q")
			fail(r)
			if err := r.in.Ask(bg, q); !errors.Is(err, down) {
				t.Fatalf("Ask = %v", err)
			}
			r.set(t, core.PermInstruct, core.TalkNobody, t0.Add(time.Minute))
			if err := r.in.Ask(bg, q); err != nil {
				t.Fatalf("the retry: %v", err)
			}
			got := r.rows()
			if len(got) != rows+1 {
				t.Fatalf("%d posts", len(got)-rows)
			}
			wantRight(t, "the retry", got[rows], core.RightTalk) // Talk is still there
		})
		t.Run(name+", nobody now", func(t *testing.T) {
			r := prepare(t)
			rows := len(r.rows())
			q := r.question("V1", "q")
			fail(r)
			if err := r.in.Ask(bg, q); !errors.Is(err, down) {
				t.Fatalf("Ask = %v", err)
			}
			r.talk(t, core.TalkNobody, t0.Add(time.Minute))
			r.set(t, core.PermInstruct, core.TalkNobody, t0.Add(time.Minute))
			if err := r.in.Ask(bg, q); err != nil {
				t.Fatalf("the retry: %v", err)
			}
			if len(r.rows()) != rows {
				t.Fatalf("a question went to the agent after its right was removed")
			}
			r.said(t, "You cannot talk to agents in this channel")
			// once is enough: the question is done
			if err := r.in.Ask(bg, q); err != nil || len(r.rows()) != rows {
				t.Fatalf("a third try: %v", err)
			}
			// the message that Slack shows says that nobody got it
			for _, u := range r.slack.Updates() {
				if strings.Contains(u.Context, "not sent") {
					return
				}
			}
			if name == "the conversation is down" {
				t.Fatalf("the message in the channel was left as if the agent had it: %+v", r.slack.Updates())
			}
		})
	}
}

// A stopped selection that is given again is a change: the person gets the
// right through another member now.
func TestANoteWhenAStoppedSelectionIsGivenAgain(t *testing.T) {
	w, n := noteDesk(t) // U1 is connected to dana
	w.save(t, core.PermInstruct, core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "dana"})
	if len(n.Notes()) != 1 {
		t.Fatalf("%+v", n.Notes())
	}
	w.connected("U1", "fay") // the selection of dana has stopped
	// the page sends the pair back as it got it: nothing changed
	w.save(t, core.PermInstruct, core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "dana"})
	if len(n.Notes()) != 1 {
		t.Fatalf("a save that changed nothing posted a note: %+v", n.Notes())
	}
	// "select again": the same Slack user, another member
	w.save(t, core.PermInstruct, core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "fay"})
	got := n.Notes()
	if len(got) != 2 || got[1].Text != "Permissions changed by boss: Instruct is now for Dana." {
		t.Fatalf("%+v", got)
	}
	// and again the same: nothing
	w.save(t, core.PermInstruct, core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "fay"})
	if len(n.Notes()) != 2 {
		t.Fatalf("%+v", n.Notes())
	}
}
