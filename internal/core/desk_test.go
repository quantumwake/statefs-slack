package core_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// deskWorld is a PeopleDesk on the fakes: acme (ten, workspace T1) and
// globex (other, workspace T2).
type deskWorld struct {
	orgs    *core.FakeOrgs
	people  *core.FakePeople
	sealer  *core.FakeSealer
	slack   *core.FakeSlackPeople
	admins  *core.FakeAdmins
	replies *core.FakeWhisperer
	clock   *core.FakeClock
	desk    *core.PeopleDesk
	seq     byte
}

var acmeAdmin = core.Principal{Tenant: "ten", TenantSlug: "acme", Username: "boss", IsAdmin: true, Caps: []string{"read", "manage"}}

func newDesk(t *testing.T) *deskWorld {
	t.Helper()
	w := &deskWorld{orgs: core.NewFakeOrgs(), sealer: core.NewFakeSealer("k1"), admins: core.NewFakeAdmins(), replies: &core.FakeWhisperer{}, clock: core.NewFakeClock(t0),
		slack: &core.FakeSlackPeople{Bot: "xoxb-a", People: []core.SlackUser{
			{ID: "U1", Name: "Dana", RealName: "Dana Fox", Picture: "https://img/u1"}, {ID: "U2", Name: "eve"}, {ID: "U3", Name: "dana"},
			{ID: "UBOT", Name: "dana-bot", Outside: true}, {ID: "U9", Name: "gone", Outside: true}}}}
	w.people = core.NewFakePeople(w.orgs)
	for _, o := range []core.Org{{Tenant: "ten", TenantSlug: "acme", TeamID: "T1", TeamName: "Acme"}, {Tenant: "other", TenantSlug: "globex", TeamID: "T2", TeamName: "Globex"}} {
		o.State = core.OrgConnected
		o.SealedBotToken, _ = w.sealer.Seal(o.Tenant, core.FieldBotToken, []byte("xoxb-a"))
		if err := errors.Join(w.orgs.Put(bg, o), w.orgs.PutLink(bg, core.LinkRecord{Tenant: o.Tenant, Conversation: "talk", Channel: "C1"})); err != nil {
			t.Fatal(err)
		}
	}
	for bearer, who := range map[string]core.Principal{
		"dana":  {Tenant: "ten", TenantSlug: "acme", Username: "dana", Caps: []string{"read"}},
		"eve":   {Tenant: "ten", TenantSlug: "acme", Username: "eve", Caps: []string{"read"}},
		"blind": {Tenant: "ten", TenantSlug: "acme", Username: "blind", Caps: []string{"write"}},
		"svc":   {Tenant: "ten", TenantSlug: "acme", Username: "svc", Caps: []string{"read"}},
		"hank":  {Tenant: "other", TenantSlug: "globex", Username: "hank", Caps: []string{"read"}},
	} {
		w.admins.Allow(bearer, who)
		kind := core.KindPerson
		if bearer == "svc" {
			kind = "service"
		}
		w.admins.Seat(who.Tenant, core.Member{Username: who.Username, Kind: kind})
	}
	w.desk = core.NewPeopleDesk(w.orgs, w.people, w.sealer, w.slack, w.admins, w.replies, func(code, org string) string { return "https://home/#" + code + "@" + org }, w.clock).
		WithRandom(func(b []byte) error {
			w.seq++
			b[0] = w.seq
			return nil
		})
	return w
}

// code types /statefs connect and answers the code of the link.
func (w *deskWorld) code(t *testing.T, team, user string) string {
	t.Helper()
	text, err := w.desk.Command(bg, core.SlackCommand{Team: team, User: user, Text: " Connect ", ReplyURL: "https://hooks.slack.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(text, "https://home/#")
	code, _, _ := strings.Cut(rest, "@")
	if !ok || !core.WellFormedToken(code) {
		t.Fatalf("no link in %q", text)
	}
	return code
}

func TestConnectAPerson(t *testing.T) {
	w := newDesk(t)
	code := w.code(t, "T1", "U1")
	got, err := w.desk.Preview(bg, "dana", code)
	want := core.ConnectPreview{SlackUser: w.slack.People[0], TeamID: "T1", TeamName: "Acme", Org: "acme", Member: "dana", ExpiresAt: t0.Add(10 * time.Minute)}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Preview = %+v, %v", got, err)
	}
	if list, _ := w.people.PeopleOf(bg, "ten", "T1"); len(list) != 0 {
		t.Fatalf("a look at the link connected somebody: %+v", list)
	}
	w.clock.Advance(time.Minute)
	p, err := w.desk.Confirm(bg, "dana", code)
	if err != nil || p != (core.Person{Tenant: "ten", Team: "T1", SlackUser: "U1", Member: "dana", ConnectedAt: t0.Add(time.Minute)}) {
		t.Fatalf("Confirm = %+v, %v", p, err)
	}
	if stored, err := w.people.Person(bg, "ten", "T1", "U1"); err != nil || stored != p {
		t.Fatalf("stored %+v, %v", stored, err)
	}
	said := w.replies.Said()
	if len(said) != 1 || said[0].Channel != "https://hooks.slack.com/x" || !strings.Contains(said[0].Text, "*dana* of acme") || !strings.Contains(said[0].Text, "/statefs disconnect") {
		t.Fatalf("the Slack side was told %+v", said)
	}
	for _, f := range []func(context.Context, string, string) error{
		func(c context.Context, b, k string) error { _, err := w.desk.Preview(c, b, k); return err },
		func(c context.Context, b, k string) error { _, err := w.desk.Confirm(c, b, k); return err },
	} {
		if err := f(bg, "dana", code); !errors.Is(err, core.ErrCodeExpired) {
			t.Fatalf("the link worked twice: %v", err)
		}
	}
	text, err := w.desk.Command(bg, core.SlackCommand{Team: "T1", User: "U1", Text: "disconnect"})
	if err != nil || !strings.Contains(text, "*dana*") {
		t.Fatalf("%q, %v", text, err)
	}
	text, err = w.desk.Command(bg, core.SlackCommand{Team: "T1", User: "U1", Text: "disconnect"})
	if err != nil || !strings.Contains(text, "is not connected") {
		t.Fatalf("%q, %v", text, err)
	}
}

func TestConnectAPersonRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		bearer string
		change func(w *deskWorld)
		user   string
		want   error
	}{
		"a token nobody knows":       {bearer: "junk", want: core.ErrUnauthorized},
		"an account with no read":    {bearer: "blind", want: core.ErrNotPerson},
		"a service":                  {bearer: "svc", want: core.ErrNotPerson},
		"an account of another org":  {bearer: "hank", want: core.ErrWrongOrg},
		"too late":                   {bearer: "dana", change: func(w *deskWorld) { w.clock.Advance(10 * time.Minute) }, want: core.ErrCodeExpired},
		"the org left Slack":         {bearer: "dana", change: func(w *deskWorld) { _ = w.orgs.Delete(bg, "ten") }, want: core.ErrCodeExpired},
		"the org was disconnected":   {bearer: "dana", change: func(w *deskWorld) { w.put("ten", "T1", core.OrgDisconnected) }, want: core.ErrCodeExpired},
		"the org changed workspace":  {bearer: "dana", change: func(w *deskWorld) { w.put("ten", "T7", core.OrgConnected) }, want: core.ErrCodeExpired},
		"a bot":                      {bearer: "dana", user: "UBOT", want: core.ErrBadInput},
		"a Slack user who is gone":   {bearer: "dana", user: "U404", want: core.ErrBadInput},
		"dana is another Slack user": {bearer: "dana", change: func(w *deskWorld) { w.connected("U2", "dana") }, want: core.ErrPersonTaken},
		"Slack does not answer":      {bearer: "dana", change: func(w *deskWorld) { w.slack.Err = core.ErrTokenInvalid }, want: core.ErrTokenInvalid},
		"a newer link of the same one": {bearer: "dana", change: func(w *deskWorld) {
			_, _ = w.desk.Command(bg, core.SlackCommand{Team: "T1", User: "U1", Text: "connect"})
		}, want: core.ErrCodeExpired},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDesk(t)
			user := c.user
			if user == "" {
				user = "U1"
			}
			code := w.code(t, "T1", user)
			if c.change != nil {
				c.change(w)
			}
			if _, err := w.desk.Confirm(bg, c.bearer, code); !errors.Is(err, c.want) {
				t.Fatalf("Confirm = %v, want %v", err, c.want)
			}
			if _, err := w.people.Person(bg, "ten", "T1", user); !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("a refused connection was stored (%v)", err)
			}
			if len(w.replies.Said()) != 0 {
				t.Fatalf("Slack was told of a refused connection: %+v", w.replies.Said())
			}
		})
	}
	w := newDesk(t)
	for _, code := range []string{"", "x", strings.Repeat("A", core.TokenLen)} {
		if _, err := w.desk.Preview(bg, "dana", code); !errors.Is(err, core.ErrCodeExpired) {
			t.Errorf("Preview of %q = %v", code, err)
		}
	}
}

func (w *deskWorld) put(tenant, team, state string) {
	o, _ := w.orgs.Get(bg, tenant)
	o.TeamID, o.State = team, state
	_ = w.orgs.Put(bg, o)
}

func (w *deskWorld) connected(user, member string) {
	if err := w.people.PutPerson(bg, core.Person{Tenant: "ten", Team: "T1", SlackUser: user, Member: member, ConnectedAt: t0}); err != nil {
		panic(err)
	}
}

func TestCommands(t *testing.T) {
	w := newDesk(t)
	for _, text := range []string{"", "help", "agents", "connectx"} {
		if got, err := w.desk.Command(bg, core.SlackCommand{Team: "T1", User: "U1", Text: text}); err != nil || !strings.Contains(got, "`/statefs connect`") {
			t.Errorf("%q = %q, %v", text, got, err)
		}
	}
	for _, c := range []core.SlackCommand{{Team: "T1"}, {User: "U1"}, {Team: "T1", User: "U1>"}} {
		if _, err := w.desk.Command(bg, c); !errors.Is(err, core.ErrBadInput) {
			t.Errorf("%+v = %v", c, err)
		}
	}
	for _, word := range []string{"connect", "disconnect"} {
		if got, err := w.desk.Command(bg, core.SlackCommand{Team: "T404", User: "U1", Text: word}); err != nil || !strings.Contains(got, "not connected to a statefs organization") {
			t.Errorf("%s in an unknown workspace = %q, %v", word, got, err)
		}
		w.people.SetErr(errors.New("down"))
		if _, err := w.desk.Command(bg, core.SlackCommand{Team: "T1", User: "U1", Text: word}); err == nil {
			t.Errorf("%s with the store down worked", word)
		}
		w.people.SetErr(nil)
		w.orgs.SetErr(errors.New("down"))
		if _, err := w.desk.Command(bg, core.SlackCommand{Team: "T1", User: "U1", Text: word}); err == nil {
			t.Errorf("%s with the records down worked", word)
		}
		w.orgs.SetErr(nil)
	}
	w.desk.WithRandom(func([]byte) error { return errors.New("no random") })
	if _, err := w.desk.Command(bg, core.SlackCommand{Team: "T1", User: "U1", Text: "connect"}); err == nil {
		t.Error("connect with no random source worked")
	}
}

func TestSearchAndList(t *testing.T) {
	w := newDesk(t)
	w.connected("U3", "dana")
	got, err := w.search("talk", " DAN ")
	if err != nil || len(got) != 2 || got[0].ID != "U1" || got[0].Member != "" || got[1].ID != "U3" || got[1].Member != "dana" {
		t.Fatalf("Search = %+v, %v (no bot, no user who is gone)", got, err)
	}
	for q, id := range map[string]string{"fox": "U1", "u2": "U2"} {
		if got, err := w.search("talk", q); err != nil || len(got) != 1 || got[0].ID != id {
			t.Errorf("Search %s = %+v, %v", q, got, err)
		}
	}
	for _, q := range []string{"", "  ", strings.Repeat("x", 101)} {
		if _, err := w.search("talk", q); !errors.Is(err, core.ErrBadInput) {
			t.Errorf("Search %q = %v", q, err)
		}
	}
	list, err := w.desk.List(bg, acmeAdmin)
	if err != nil || len(list) != 1 || list[0].Member != "dana" || list[0].Name != "dana" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if w.slack.Calls() != 1 || w.slack.Lookups() != 5 {
		t.Fatalf("Slack was asked %d times for the members and %d times for a name; want once, and once for each person", w.slack.Calls(), w.slack.Lookups())
	}
	w.clock.Advance(11 * time.Minute)
	w.slack.Err = errors.New("down")
	if _, err := w.search("talk", "dana"); err == nil {
		t.Fatal("Search with Slack down worked")
	}
	if list, err := w.desk.List(bg, acmeAdmin); err != nil || len(list) != 1 || list[0].Name != "dana" {
		t.Fatalf("List with Slack down = %+v, %v: the names that were read still show", list, err)
	}
	// the admin of another organization neither sees nor ends it
	globex := core.Principal{Tenant: "other", Username: "x"}
	if list, err := w.desk.List(bg, globex); err != nil || len(list) != 0 {
		t.Fatalf("%+v, %v", list, err)
	}
	if err := w.desk.Remove(bg, globex, "U3"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.people.Person(bg, "ten", "T1", "U3"); err != nil {
		t.Fatalf("another organization ended the connection: %v", err)
	}
	if err := w.desk.Remove(bg, acmeAdmin, "U3"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.people.Person(bg, "ten", "T1", "U3"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("Remove left the connection: %v", err)
	}
	// many people with one name
	w.slack.Err = nil
	for i := range 30 {
		w.slack.People = append(w.slack.People, core.SlackUser{ID: fmt.Sprintf("U5%02d", i), Name: "sam"})
	}
	if got, err := w.search("talk", "sam"); err != nil || len(got) != 20 {
		t.Fatalf("Search = %d people, %v", len(got), err)
	}
}

func TestSetTalk(t *testing.T) {
	w := newDesk(t)
	w.connected("U1", "dana")
	set := func(mode string, people ...core.TalkPerson) error {
		return w.desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{core.PermTalk: {Mode: mode, People: people}})
	}
	many := make([]core.TalkPerson, 201)
	for i := range many {
		many[i].SlackUser = fmt.Sprintf("U%d", i)
	}
	for name, err := range map[string]error{
		"a mode nobody knows": set("everyone"), "no mode": set(""), "all with people": set(core.TalkAll, core.TalkPerson{SlackUser: "U1", Member: "dana"}),
		"not an id": set(core.TalkSelected, core.TalkPerson{SlackUser: "U1>"}), "no id": set(core.TalkSelected, core.TalkPerson{}),
		"twice": set(core.TalkSelected, core.TalkPerson{SlackUser: "U2"}, core.TalkPerson{SlackUser: "U2"}), "a bot": set(core.TalkSelected, core.TalkPerson{SlackUser: "UBOT"}),
		"too many": set(core.TalkSelected, many...),
	} {
		if !errors.Is(err, core.ErrBadInput) {
			t.Errorf("%s = %v, want ErrBadInput", name, err)
		}
	}
	if err := set(core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "dana"}, core.TalkPerson{SlackUser: "U2"}); err != nil {
		t.Fatal(err)
	}
	w.connected("U1", "fay")
	all, err := w.desk.Permissions(bg, acmeAdmin, "talk")
	v := all[core.PermTalk]
	if err != nil || v.Mode != core.TalkSelected || v.ChangedBy != "boss" || !v.ChangedAt.Equal(t0) || len(v.Selected) != 2 {
		t.Fatalf("%+v, %v", v, err)
	}
	if u := v.Selected[0]; u.SlackUser != "U1" || u.Member != "dana" || u.Connected != "fay" || u.Name != "Dana" || u.Picture == "" {
		t.Fatalf("a stopped selection shows as %+v", u)
	}
	if u := v.Selected[1]; u.SlackUser != "U2" || u.Member != "" || u.Connected != "" {
		t.Fatalf("a waiting selection shows as %+v", u)
	}
	// a person who left Slack can stay in the list, and can not be added
	w.slack.People = w.slack.People[1:]
	w.clock.Advance(11 * time.Minute)
	if err := set(core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "dana"}); err != nil {
		t.Fatal(err)
	}
	if err := set(core.TalkNobody); err != nil {
		t.Fatal(err)
	}
	if err := set(core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "fay"}); !errors.Is(err, core.ErrNotInChannel) {
		t.Fatalf("a person who left Slack was selected: %v", err)
	}
	if all, err := w.desk.Permissions(bg, acmeAdmin, "talk"); err != nil || all[core.PermTalk].Mode != core.TalkNobody || len(all[core.PermTalk].Selected) != 0 {
		t.Fatalf("%+v, %v", v, err)
	}
	if err := w.desk.SetPermissions(bg, acmeAdmin, "nothing", map[string]core.PermissionChange{core.PermTalk: {Mode: core.TalkAll}}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("an unknown link = %v", err)
	}
	w.slack.Err = core.ErrTokenInvalid
	w.clock.Advance(11 * time.Minute)
	if err := set(core.TalkSelected, core.TalkPerson{SlackUser: "U2"}); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("with Slack down = %v", err)
	}
}

func TestTheDeskNeedsAConnectedOrganization(t *testing.T) {
	calls := func(w *deskWorld) map[string]error {
		_, list := w.desk.List(bg, acmeAdmin)
		_, search := w.search("talk", "x")
		_, perms := w.desk.Permissions(bg, acmeAdmin, "talk")
		return map[string]error{"List": list, "Search": search, "Permissions": perms, "SetPermissions": w.desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{core.PermTalk: {Mode: core.TalkAll}}), "Remove": w.desk.Remove(bg, acmeAdmin, "U1")}
	}
	w := newDesk(t)
	w.put("ten", "T1", core.OrgDisconnected)
	for name, err := range calls(w) {
		if !errors.Is(err, core.ErrNotConnected) {
			t.Errorf("%s of a disconnected organization = %v", name, err)
		}
	}
	_ = w.orgs.Delete(bg, "ten")
	for name, err := range calls(w) {
		if !errors.Is(err, core.ErrNotConnected) {
			t.Errorf("%s of no organization = %v", name, err)
		}
	}
	w = newDesk(t)
	w.people.SetErr(errors.New("down"))
	for name, err := range calls(w) {
		if name != "Search" && err == nil {
			t.Errorf("%s with the store down worked", name)
		}
	}
	w.people.SetErr(nil)
	w.orgs.SetErr(errors.New("down"))
	for name, err := range calls(w) {
		if err == nil || errors.Is(err, core.ErrNotConnected) {
			t.Errorf("%s with the records down = %v", name, err)
		}
	}
}

// search is Search as a page of one link sees it: nobody found while names
// are still to be read is ErrNamesLoading.
func (w *deskWorld) search(conversation, q string) ([]core.FoundUser, error) {
	got, loading, err := w.desk.Search(bg, acmeAdmin, conversation, q)
	if err == nil && loading && len(got) == 0 {
		err = core.ErrNamesLoading
	}
	return got, err
}

// roomOf puts n people in the Slack channel of acme's link, in a workspace
// that has many more.
func (w *deskWorld) roomOf(n int) {
	w.slack.In = map[string][]string{"C1": nil}
	for i := range n + 5000 {
		id := fmt.Sprintf("UX%05d", i)
		w.slack.People = append(w.slack.People, core.SlackUser{ID: id, Name: fmt.Sprintf("person %05d", i)})
		if i < n {
			w.slack.In["C1"] = append(w.slack.In["C1"], id)
		}
	}
}

func TestSearchStaysInTheChannelOfTheLink(t *testing.T) {
	w := newDesk(t)
	if err := w.orgs.PutLink(bg, core.LinkRecord{Tenant: "ten", Conversation: "staff", Channel: "G1"}); err != nil {
		t.Fatal(err)
	}
	w.slack.In = map[string][]string{"C1": {"U1", "UBOT"}, "G1": {"U3"}}
	search := func(conversation, q string) string {
		t.Helper()
		got, err := w.search(conversation, q)
		if err != nil {
			t.Fatalf("Search in %q: %v", conversation, err)
		}
		ids := ""
		for _, u := range got {
			ids += u.ID + " "
		}
		return ids
	}
	if got := search("talk", "dana"); got != "U1 " {
		t.Errorf("in the link talk: %q", got)
	}
	if got := search("staff", "dana"); got != "U3 " {
		t.Errorf("in the link staff: %q", got)
	}
	if got := search("", "dana"); got != "U1 U3 " {
		t.Errorf("in all links: %q", got)
	}
	if got := search("talk", "u2"); got != "" {
		t.Errorf("the id of a person who is not in the channel found %q", got)
	}
	if w.slack.Lookups() != 3 {
		t.Errorf("%d names were read, want those of the 3 members", w.slack.Lookups())
	}
	if _, err := w.search("nothing", "dana"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no such link = %v", err)
	}
	// Only a person of the channel can be selected, and a save that adds
	// nobody asks Slack nothing.
	set := func(id string) error {
		return w.desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{core.PermTalk: {Mode: core.TalkSelected, People: []core.TalkPerson{{SlackUser: id}}}})
	}
	if err := set("U3"); !errors.Is(err, core.ErrNotInChannel) {
		t.Errorf("a person of another channel was selected: %v", err)
	}
	if err := set("U1"); err != nil {
		t.Error(err)
	}
	// The bot was removed from one channel: its own search says so, and the
	// search in all links goes on with the other.
	w.clock.Advance(6 * time.Minute)
	delete(w.slack.In, "C1")
	if _, err := w.search("talk", "dana"); !errors.Is(err, core.ErrNotMember) {
		t.Errorf("a channel that the bot cannot see = %v", err)
	}
	if got := search("", "dana"); got != "U3 " {
		t.Errorf("in all links, without one: %q", got)
	}
	if err := set("U1"); err != nil {
		t.Errorf("a person who is selected already: %v", err)
	}
}

// heldClock is a FakeClock whose Sleep waits for the test, so that the
// reading in the background does nothing until the test lets it.
type heldClock struct {
	*core.FakeClock
	let chan struct{}
}

func (c heldClock) Sleep(ctx context.Context, d time.Duration) error {
	<-c.let
	return c.FakeClock.Sleep(ctx, d)
}

func TestALargeChannelIsReadAtThePaceOfSlack(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	w.connected("UX00299", "dana")
	let := make(chan struct{})
	w.desk = core.NewPeopleDesk(w.orgs, w.people, w.sealer, w.slack, w.admins, w.replies, func(code, _ string) string { return code }, heldClock{w.clock, let})

	// Typing a name is many searches. Together they read no more names than
	// Slack allows in a minute, and the members once.
	for _, q := range []string{"p", "pe", "per", "pers", "person 00150"} {
		if _, err := w.search("talk", q); err != nil && !errors.Is(err, core.ErrNamesLoading) {
			t.Fatal(err)
		}
	}
	if w.slack.Lookups() != 80 || w.slack.Calls() != 1 {
		t.Fatalf("5 searches read %d names and %d lists of members, want 80 and 1", w.slack.Lookups(), w.slack.Calls())
	}
	// Nobody found is not the truth yet, and the page is told so.
	if _, err := w.search("talk", "person 00150"); !errors.Is(err, core.ErrNamesLoading) {
		t.Fatalf("a name that is not read yet = %v, want ErrNamesLoading", err)
	}
	// The connected person is the last of the channel and was read first.
	if got, err := w.search("talk", "person 00299"); err != nil || len(got) != 1 || got[0].Member != "dana" {
		t.Fatalf("the connected person = %+v, %v", got, err)
	}
	// The background reads the rest, over some minutes.
	close(let)
	deadline := time.Now().Add(5 * time.Second)
	for w.slack.Lookups() < 300 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got, err := w.search("talk", "person 00150"); err != nil || len(got) != 1 || w.slack.Lookups() != 300 {
		t.Fatalf("after the background: %+v, %v, %d names read", got, err, w.slack.Lookups())
	}
	if took := w.clock.Now().Sub(t0); took < 3*time.Minute {
		t.Errorf("300 names were read in %s, faster than Slack allows", took)
	}
}

func TestSearchWaitsWhenSlackSaysSo(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	w.desk = core.NewPeopleDesk(w.orgs, w.people, w.sealer, w.slack, w.admins, w.replies, func(code, _ string) string { return code }, heldClock{w.clock, make(chan struct{})})
	w.slack.UserErr = &core.RateLimitError{After: 5 * time.Minute}
	if _, err := w.search("talk", "person"); !errors.Is(err, core.ErrNamesLoading) {
		t.Fatalf("a 429 for the names = %v, want ErrNamesLoading", err)
	}
	asked := w.slack.Lookups()
	if asked > 16 {
		t.Errorf("%d more calls after the first 429", asked)
	}
	w.clock.Advance(4 * time.Minute)
	_, _ = w.search("talk", "person")
	if w.slack.Lookups() != asked {
		t.Errorf("Slack was asked again before its Retry-After")
	}
	w.slack.UserErr = nil
	w.clock.Advance(2 * time.Minute)
	if got, err := w.search("talk", "person"); err != nil || len(got) != 20 {
		t.Fatalf("after the Retry-After: %d people, %v", len(got), err)
	}
	// The members of the channel: what was read before is still good.
	w.clock.Advance(6 * time.Minute)
	w.slack.Err = &core.RateLimitError{After: time.Minute}
	if got, err := w.search("talk", "person"); err != nil || len(got) != 20 {
		t.Fatalf("with a 429 for the members: %d people, %v", len(got), err)
	}
}
