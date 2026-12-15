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
	got, err := w.desk.Search(bg, acmeAdmin, " DAN ")
	if err != nil || len(got) != 2 || got[0].ID != "U1" || got[0].Member != "" || got[1].ID != "U3" || got[1].Member != "dana" {
		t.Fatalf("Search = %+v, %v (no bot, no user who is gone)", got, err)
	}
	for q, id := range map[string]string{"fox": "U1", "u2": "U2"} {
		if got, err := w.desk.Search(bg, acmeAdmin, q); err != nil || len(got) != 1 || got[0].ID != id {
			t.Errorf("Search %s = %+v, %v", q, got, err)
		}
	}
	for _, q := range []string{"", "  ", strings.Repeat("x", 101)} {
		if _, err := w.desk.Search(bg, acmeAdmin, q); !errors.Is(err, core.ErrBadInput) {
			t.Errorf("Search %q = %v", q, err)
		}
	}
	list, err := w.desk.List(bg, acmeAdmin)
	if err != nil || len(list) != 1 || list[0].Member != "dana" || list[0].Name != "dana" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if w.slack.Calls() != 1 {
		t.Fatalf("Slack was asked %d times in 10 minutes", w.slack.Calls())
	}
	w.clock.Advance(11 * time.Minute)
	w.slack.Err = errors.New("down")
	if _, err := w.desk.Search(bg, acmeAdmin, "dana"); err == nil {
		t.Fatal("Search with Slack down worked")
	}
	if list, err := w.desk.List(bg, acmeAdmin); err != nil || len(list) != 1 || list[0].Name != "" {
		t.Fatalf("List with Slack down = %+v, %v: the ids still show", list, err)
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
	if got, err := w.desk.Search(bg, acmeAdmin, "sam"); err != nil || len(got) != 20 {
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
	if err := set(core.TalkSelected, core.TalkPerson{SlackUser: "U1", Member: "fay"}); !errors.Is(err, core.ErrBadInput) {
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
		_, search := w.desk.Search(bg, acmeAdmin, "x")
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
