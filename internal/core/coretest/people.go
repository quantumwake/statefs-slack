package coretest

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// PeopleEnv is a People and the Orgs that it belongs to.
type PeopleEnv struct {
	O core.Orgs
	P core.People
}

// People runs the contract of core.People.
func People(t *testing.T, newEnv func(t *testing.T) PeopleEnv) {
	at := time.Unix(1765000000, 0).UTC()
	setup := func(t *testing.T) PeopleEnv {
		t.Helper()
		e := newEnv(t)
		for _, err := range []error{e.O.Put(ctx(t), orgOf("t1", "T1")), e.O.Put(ctx(t), orgOf("t2", "T2")),
			e.O.PutLink(ctx(t), linkOf("t1", "talk", "C1")), e.O.PutLink(ctx(t), linkOf("t2", "talk", "C1"))} {
			if err != nil {
				t.Fatal(err)
			}
		}
		return e
	}
	person := func(user, member string, when time.Time) core.Person {
		return core.Person{Tenant: "t1", Team: "T1", SlackUser: user, Member: member, ConnectedAt: when}
	}
	put := func(t *testing.T, e PeopleEnv, p core.Person) {
		t.Helper()
		if err := e.P.PutPerson(ctx(t), p); err != nil {
			t.Fatal(err)
		}
	}
	set := func(t *testing.T, e PeopleEnv, mode string, when time.Time, people ...core.TalkPerson) error {
		t.Helper()
		return e.P.SetPermissions(ctx(t), "t1", "T1", "talk", map[string]core.TalkSettings{core.PermTalk: {Mode: mode, People: people, ChangedBy: "admin", ChangedAt: when}})
	}
	talk := func(t *testing.T, e PeopleEnv) core.TalkSettings {
		t.Helper()
		s, err := e.P.Permission(ctx(t), "t1", "talk", core.PermTalk)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	t.Run("connect, list and disconnect", func(t *testing.T) {
		e := setup(t)
		if _, err := e.P.Person(ctx(t), "t1", "T1", "U1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Person before = %v", err)
		}
		put(t, e, person("U2", "eve", at))
		put(t, e, person("U1", "dana", at))
		got, err := e.P.Person(ctx(t), "t1", "T1", "U1")
		if err != nil || got.Member != "dana" || !got.ConnectedAt.Equal(at) || got.Tenant != "t1" || got.Team != "T1" {
			t.Fatalf("Person = %+v, %v", got, err)
		}
		// another organization, and another workspace, see nobody
		for _, k := range [][2]string{{"t2", "T2"}, {"t2", "T1"}, {"t1", "T2"}} {
			if _, err := e.P.Person(ctx(t), k[0], k[1], "U1"); !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("Person of %v = %v", k, err)
			}
		}
		list, err := e.P.PeopleOf(ctx(t), "t1", "T1")
		if err != nil || len(list) != 2 || list[0].SlackUser != "U1" || list[1].SlackUser != "U2" {
			t.Fatalf("PeopleOf = %+v, %v", list, err)
		}
		// only the connection that was meant ends
		if err := e.P.DeletePerson(ctx(t), "t1", "T1", "U1", "somebody-else"); err != nil {
			t.Fatal(err)
		}
		if _, err := e.P.Person(ctx(t), "t1", "T1", "U1"); err != nil {
			t.Fatalf("a delete for another member ended the connection: %v", err)
		}
		for _, member := range []string{"dana", ""} {
			if err := e.P.DeletePerson(ctx(t), "t1", "T1", "U1", member); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.P.Person(ctx(t), "t1", "T1", "U1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Person after = %v", err)
		}
	})

	t.Run("one member is one Slack user", func(t *testing.T) {
		e := setup(t)
		put(t, e, person("U1", "dana", at))
		if err := e.P.PutPerson(ctx(t), person("U2", "dana", at)); !errors.Is(err, core.ErrPersonTaken) {
			t.Fatalf("a second Slack user of dana = %v", err)
		}
		put(t, e, person("U1", "eve", at.Add(time.Minute))) // the Slack user connects again, as eve
		got, _ := e.P.Person(ctx(t), "t1", "T1", "U1")
		if got.Member != "eve" || !got.ConnectedAt.Equal(at.Add(time.Minute)) {
			t.Fatalf("%+v", got)
		}
		put(t, e, person("U2", "dana", at)) // dana is free now
		if err := e.P.PutPerson(ctx(t), core.Person{Tenant: "nobody", Team: "T9", SlackUser: "U1", Member: "dana", ConnectedAt: at}); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("a person of an unknown organization = %v", err)
		}
	})

	t.Run("a link lets nobody talk until an admin says so", func(t *testing.T) {
		e := setup(t)
		if s := talk(t, e); s.Mode != core.TalkNobody || !s.Since.IsZero() || len(s.People) != 0 || s.ChangedBy != "" {
			t.Fatalf("%+v", s)
		}
		if _, err := e.P.Permission(ctx(t), "t1", "nothing", core.PermTalk); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Talk of an unknown link = %v", err)
		}
		err := e.P.SetPermissions(ctx(t), "t1", "T1", "nothing", map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedAt: at}})
		if !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("SetTalk of an unknown link = %v", err)
		}
	})

	t.Run("a mode keeps its start until it changes", func(t *testing.T) {
		e := setup(t)
		for i, step := range []struct {
			mode        string
			when, since time.Duration
		}{{core.TalkAll, 0, 0}, {core.TalkAll, 1, 0}, {core.TalkNobody, 2, 2}, {core.TalkAll, 3, 3}} {
			if err := set(t, e, step.mode, at.Add(step.when*time.Hour)); err != nil {
				t.Fatal(err)
			}
			s := talk(t, e)
			if s.Mode != step.mode || !s.Since.Equal(at.Add(step.since*time.Hour)) || !s.ChangedAt.Equal(at.Add(step.when*time.Hour)) || s.ChangedBy != "admin" {
				t.Fatalf("step %d: %+v", i, s)
			}
		}
		if other, err := e.P.Permission(ctx(t), "t2", "talk", core.PermTalk); err != nil || other.Mode != core.TalkNobody {
			t.Fatalf("the link of another organization changed: %+v, %v", other, err)
		}
	})

	t.Run("selected people", func(t *testing.T) {
		e := setup(t)
		put(t, e, person("U1", "dana", at))
		// the admin's page must show who is connected now
		for _, wrong := range []core.TalkPerson{{SlackUser: "U1"}, {SlackUser: "U1", Member: "eve"}, {SlackUser: "U2", Member: "eve"}} {
			if err := set(t, e, core.TalkSelected, at, wrong); !errors.Is(err, core.ErrSelectionChanged) {
				t.Fatalf("select %+v = %v", wrong, err)
			}
		}
		if s := talk(t, e); s.Mode != core.TalkNobody {
			t.Fatalf("a refused change was stored: %+v", s)
		}
		if err := set(t, e, core.TalkSelected, at, core.TalkPerson{SlackUser: "U2"}, core.TalkPerson{SlackUser: "U1", Member: "dana"}); err != nil {
			t.Fatal(err)
		}
		want := func(people ...core.TalkPerson) {
			t.Helper()
			got := talk(t, e).People
			for i := range got {
				got[i].Since = got[i].Since.UTC()
			}
			if !reflect.DeepEqual(got, people) {
				t.Fatalf("people = %+v\nwant     %+v", got, people)
			}
		}
		u1 := core.TalkPerson{SlackUser: "U1", Member: "dana", Since: at}
		want(u1, core.TalkPerson{SlackUser: "U2", Since: at})

		// the first connection of a waiting person fills the selection
		put(t, e, person("U2", "eve", at.Add(time.Minute)))
		u2 := core.TalkPerson{SlackUser: "U2", Member: "eve", Since: at}
		want(u1, u2)

		// a connection to another member does not move it
		put(t, e, person("U1", "fay", at.Add(time.Hour)))
		want(u1, u2)

		// a save for another reason selects nobody again
		later := at.Add(2 * time.Hour)
		if err := set(t, e, core.TalkSelected, later, core.TalkPerson{SlackUser: "U1", Member: "dana"}, core.TalkPerson{SlackUser: "U2", Member: "eve"}, core.TalkPerson{SlackUser: "U3"}); err != nil {
			t.Fatal(err)
		}
		want(u1, u2, core.TalkPerson{SlackUser: "U3", Since: later})

		// to select again is a new selection, with a new start
		if err := set(t, e, core.TalkSelected, later.Add(time.Hour), core.TalkPerson{SlackUser: "U1", Member: "fay"}); err != nil {
			t.Fatal(err)
		}
		want(core.TalkPerson{SlackUser: "U1", Member: "fay", Since: later.Add(time.Hour)})

		// the mode nobody forgets them
		if err := set(t, e, core.TalkNobody, later.Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		want()
	})

	t.Run("the setting belongs to the pair", func(t *testing.T) {
		e := setup(t)
		same := linkOf("t1", "talk", "C1")
		on := func() {
			t.Helper()
			if err := set(t, e, core.TalkSelected, at, core.TalkPerson{SlackUser: "U7"}); err != nil {
				t.Fatal(err)
			}
		}
		on()
		if err := e.O.PutLink(ctx(t), same); err != nil {
			t.Fatal(err)
		}
		if err := e.O.SetLinkState(ctx(t), "t1", "talk", core.LinkRunning, ""); err != nil {
			t.Fatal(err)
		}
		if s := talk(t, e); s.Mode != core.TalkSelected {
			t.Fatalf("the same link again, or its state, ended the setting: %+v", s)
		}
		kinds := same
		kinds.Kinds = []string{"post.claim", "post.move"}
		if err := e.O.PutLink(ctx(t), kinds); err != nil {
			t.Fatal(err)
		}
		if s := talk(t, e); s.Mode != core.TalkSelected || len(s.People) != 1 {
			t.Fatalf("other kinds on the link ended the setting: %+v", s)
		}
		channel, conversation := same, same
		channel.Channel, conversation.ConversationID = "C2", "another"
		for name, change := range map[string]func() error{
			"another channel":      func() error { return e.O.PutLink(ctx(t), channel) },
			"another conversation": func() error { return e.O.PutLink(ctx(t), conversation) },
			"removed and added": func() error {
				return errors.Join(e.O.DeleteLink(ctx(t), "t1", "talk"), e.O.PutLink(ctx(t), same))
			},
		} {
			if err := e.O.PutLink(ctx(t), same); err != nil {
				t.Fatal(err)
			}
			on()
			if err := change(); err != nil {
				t.Fatal(err)
			}
			if s := talk(t, e); s.Mode != core.TalkNobody || len(s.People) != 0 {
				t.Fatalf("%s: the setting stayed: %+v", name, s)
			}
		}
	})

	t.Run("Talk and Approve are apart", func(t *testing.T) {
		e := setup(t)
		read := func(perm string) core.TalkSettings {
			t.Helper()
			s, err := e.P.Permission(ctx(t), "t1", "talk", perm)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		set := func(next map[string]core.TalkSettings) error {
			return e.P.SetPermissions(ctx(t), "t1", "T1", "talk", next)
		}
		one := func(user, member string) core.TalkSettings {
			return core.TalkSettings{Mode: core.TalkSelected, People: []core.TalkPerson{{SlackUser: user, Member: member}}, ChangedBy: "admin", ChangedAt: at}
		}
		if err := set(map[string]core.TalkSettings{core.PermApprove: one("U1", "")}); err != nil {
			t.Fatal(err)
		}
		if a, s := read(core.PermApprove), read(core.PermTalk); a.Mode != core.TalkSelected || len(a.People) != 1 || s.Mode != core.TalkNobody {
			t.Fatalf("approve = %+v, talk = %+v", a, s)
		}
		if err := set(map[string]core.TalkSettings{core.PermTalk: one("U2", "")}); err != nil {
			t.Fatal(err)
		}
		if a, s := read(core.PermApprove), read(core.PermTalk); a.People[0].SlackUser != "U1" || s.People[0].SlackUser != "U2" {
			t.Fatalf("approve = %+v, talk = %+v", a, s)
		}
		// the first connection fills the selection of both
		put(t, e, person("U1", "dana", at))
		if a := read(core.PermApprove); a.People[0].Member != "dana" {
			t.Fatalf("a waiting person stayed waiting: %+v", a)
		}
		// both, or none of them
		err := set(map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedAt: at}, core.PermApprove: one("U1", "eve")})
		if !errors.Is(err, core.ErrSelectionChanged) {
			t.Fatalf("a changed selection = %v", err)
		}
		if a, s := read(core.PermApprove), read(core.PermTalk); a.People[0].Member != "dana" || s.Mode != core.TalkSelected {
			t.Fatalf("one of two was stored: approve = %+v, talk = %+v", a, s)
		}
		if err := set(map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkNobody, ChangedAt: at}, core.PermApprove: {Mode: core.TalkAll, ChangedAt: at}}); err != nil {
			t.Fatal(err)
		}
		if a, s := read(core.PermApprove), read(core.PermTalk); a.Mode != core.TalkAll || len(a.People) != 0 || s.Mode != core.TalkNobody {
			t.Fatalf("approve = %+v, talk = %+v", a, s)
		}
		// another channel ends both
		if err := e.O.PutLink(ctx(t), linkOf("t1", "talk", "C7")); err != nil {
			t.Fatal(err)
		}
		if a := read(core.PermApprove); a.Mode != core.TalkNobody {
			t.Fatalf("the permission went to another channel: %+v", a)
		}
		if _, err := e.P.Permission(ctx(t), "t1", "talk", "deploy"); !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("an unknown permission = %v", err)
		}
		if err := set(map[string]core.TalkSettings{"deploy": {Mode: core.TalkAll, ChangedAt: at}}); !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("set an unknown permission = %v", err)
		}
	})

	t.Run("Instruct is apart from Talk and Approve", func(t *testing.T) {
		e := setup(t)
		read := func(perm string) core.TalkSettings {
			t.Helper()
			s, err := e.P.Permission(ctx(t), "t1", "talk", perm)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		set := func(next map[string]core.TalkSettings) error {
			return e.P.SetPermissions(ctx(t), "t1", "T1", "talk", next)
		}
		one := func(user, member string) core.TalkSettings {
			return core.TalkSettings{Mode: core.TalkSelected, People: []core.TalkPerson{{SlackUser: user, Member: member}}, ChangedBy: "admin", ChangedAt: at}
		}
		if i := read(core.PermInstruct); i.Mode != core.TalkNobody || len(i.People) != 0 {
			t.Fatalf("the default is %+v", i)
		}
		if err := set(map[string]core.TalkSettings{core.PermInstruct: one("U1", "")}); err != nil {
			t.Fatal(err)
		}
		if i, a, s := read(core.PermInstruct), read(core.PermApprove), read(core.PermTalk); i.Mode != core.TalkSelected || len(i.People) != 1 || i.ChangedBy != "admin" || a.Mode != core.TalkNobody || s.Mode != core.TalkNobody {
			t.Fatalf("instruct = %+v, approve = %+v, talk = %+v", i, a, s)
		}
		// Talk and Approve do not touch it
		if err := set(map[string]core.TalkSettings{core.PermTalk: one("U2", ""), core.PermApprove: {Mode: core.TalkAll, ChangedAt: at}}); err != nil {
			t.Fatal(err)
		}
		if i := read(core.PermInstruct); i.People[0].SlackUser != "U1" || i.Mode != core.TalkSelected {
			t.Fatalf("instruct = %+v", i)
		}
		// the first connection fills the waiting selection of Instruct too
		put(t, e, person("U1", "dana", at))
		if i := read(core.PermInstruct); i.People[0].Member != "dana" {
			t.Fatalf("a waiting person stayed waiting: %+v", i)
		}
		// all of the three, or none of them
		err := set(map[string]core.TalkSettings{core.PermInstruct: one("U1", "eve"), core.PermApprove: {Mode: core.TalkNobody, ChangedAt: at}})
		if !errors.Is(err, core.ErrSelectionChanged) {
			t.Fatalf("a changed selection = %v", err)
		}
		if i, a := read(core.PermInstruct), read(core.PermApprove); i.People[0].Member != "dana" || a.Mode != core.TalkAll {
			t.Fatalf("one of two was stored: instruct = %+v, approve = %+v", i, a)
		}
		// a change of mode, and the time that only a change moves
		if err := set(map[string]core.TalkSettings{core.PermInstruct: {Mode: core.TalkAll, ChangedAt: at.Add(time.Hour)}}); err != nil {
			t.Fatal(err)
		}
		if i := read(core.PermInstruct); i.Mode != core.TalkAll || len(i.People) != 0 || !i.Since.Equal(at.Add(time.Hour)) {
			t.Fatalf("instruct = %+v", i)
		}
		if err := set(map[string]core.TalkSettings{core.PermInstruct: {Mode: core.TalkAll, ChangedAt: at.Add(2 * time.Hour)}}); err != nil {
			t.Fatal(err)
		}
		if i := read(core.PermInstruct); !i.Since.Equal(at.Add(time.Hour)) {
			t.Fatalf("a save with no change moved Since: %+v", i)
		}
		// another channel ends it, with the others
		if err := e.O.PutLink(ctx(t), linkOf("t1", "talk", "C7")); err != nil {
			t.Fatal(err)
		}
		if i := read(core.PermInstruct); i.Mode != core.TalkNobody || len(i.People) != 0 {
			t.Fatalf("the permission went to another channel: %+v", i)
		}
		// a link that goes takes the setting with it
		if err := set(map[string]core.TalkSettings{core.PermInstruct: {Mode: core.TalkAll, ChangedAt: at}}); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(e.O.DeleteLink(ctx(t), "t1", "talk"), e.O.PutLink(ctx(t), linkOf("t1", "talk", "C7"))); err != nil {
			t.Fatal(err)
		}
		if i := read(core.PermInstruct); i.Mode != core.TalkNobody {
			t.Fatalf("the setting stayed with the removed link: %+v", i)
		}
		if _, err := e.P.Permission(ctx(t), "t1", "nowhere", core.PermInstruct); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("an unknown link = %v", err)
		}
		// Merge, Release and Delete are stored apart from Instruct and from each
		// other, in the same table
		for _, name := range core.SubPerms {
			if m := read(name); m.Mode != core.TalkNobody || len(m.People) != 0 {
				t.Fatalf("%s starts as %+v", name, m)
			}
		}
		if err := set(map[string]core.TalkSettings{core.PermInstruct: {Mode: core.TalkAll, ChangedAt: at}, core.PermMerge: one("U1", "dana"), core.PermDelete: {Mode: core.TalkAll, ChangedAt: at}}); err != nil {
			t.Fatal(err)
		}
		if i, m, r, d := read(core.PermInstruct), read(core.PermMerge), read(core.PermRelease), read(core.PermDelete); i.Mode != core.TalkAll || m.Mode != core.TalkSelected || m.People[0].Member != "dana" || r.Mode != core.TalkNobody || d.Mode != core.TalkAll {
			t.Fatalf("instruct = %+v, merge = %+v, release = %+v, delete = %+v", i, m, r, d)
		}
		if err := set(map[string]core.TalkSettings{core.PermMerge: {Mode: core.TalkNobody, ChangedAt: at}}); err != nil {
			t.Fatal(err)
		}
		if m, d := read(core.PermMerge), read(core.PermDelete); m.Mode != core.TalkNobody || len(m.People) != 0 || d.Mode != core.TalkAll {
			t.Fatalf("merge = %+v, delete = %+v", m, d)
		}
		// another channel ends all of them
		if err := e.O.PutLink(ctx(t), linkOf("t1", "talk", "C8")); err != nil {
			t.Fatal(err)
		}
		if d := read(core.PermDelete); d.Mode != core.TalkNobody {
			t.Fatalf("a sub-permission went to another channel: %+v", d)
		}
		if _, err := e.P.Permission(ctx(t), "t1", "talk", "deploy"); !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("an unknown permission = %v", err)
		}
	})

	t.Run("the agents of a link go with the link", func(t *testing.T) {
		e := setup(t)
		agents := func() []core.Agent {
			t.Helper()
			l, err := e.P.AgentsOf(ctx(t), "t1", "talk")
			if err != nil {
				t.Fatal(err)
			}
			for i := range l {
				l[i].LastActive = l[i].LastActive.UTC()
			}
			return l
		}
		write := func(l ...core.Agent) {
			t.Helper()
			if err := e.P.PutAgents(ctx(t), "t1", "talk", l); err != nil {
				t.Fatal(err)
			}
		}
		two := []core.Agent{{Handle: "zed", Session: "s2", LastActive: at}, {Handle: "amy", Session: "s1", LastActive: at.Add(-time.Hour)}}
		write(two...)
		// the list belongs to the link: no permission is needed
		if l := agents(); !reflect.DeepEqual(l, two) {
			t.Fatalf("a link with no permission: %v, want the list", l)
		}
		if err := e.P.PutAgents(ctx(t), "t1", "nowhere", two); err != nil {
			t.Fatalf("PutAgents of an unknown link = %v", err)
		}
		if l, err := e.P.AgentsOf(ctx(t), "t1", "nowhere"); err != nil || len(l) != 0 {
			t.Fatalf("an unknown link has agents: %v, %v", l, err)
		}
		// a link that gives only Instruct has the list, and it stays when the
		// permission goes
		if err := e.P.SetPermissions(ctx(t), "t1", "T1", "talk", map[string]core.TalkSettings{core.PermInstruct: {Mode: core.TalkAll, ChangedAt: at}}); err != nil {
			t.Fatal(err)
		}
		if l := agents(); !reflect.DeepEqual(l, two) {
			t.Fatalf("Instruct only: %v", l)
		}
		if err := e.P.SetPermissions(ctx(t), "t1", "T1", "talk", map[string]core.TalkSettings{core.PermInstruct: {Mode: core.TalkNobody, ChangedAt: at}}); err != nil {
			t.Fatal(err)
		}
		if l := agents(); !reflect.DeepEqual(l, two) {
			t.Fatalf("a permission that went took the list: %v", l)
		}
		if err := set(t, e, core.TalkAll, at); err != nil {
			t.Fatal(err)
		}
		write(two...)
		write(two...) // the same again
		if l := agents(); !reflect.DeepEqual(l, two) {
			t.Fatalf("AgentsOf = %v, want the order kept", l)
		}
		if err := set(t, e, core.TalkSelected, at); err != nil {
			t.Fatal(err)
		}
		if l := agents(); len(l) != 2 {
			t.Fatalf("a change of the setting lost the agents: %v", l)
		}
		write(two[1])
		if l := agents(); !reflect.DeepEqual(l, two[1:]) {
			t.Fatalf("AgentsOf = %v, want the new list", l)
		}
		write()
		if l := agents(); len(l) != 0 {
			t.Fatalf("AgentsOf = %v, want none", l)
		}
		write(two...)
		moved := linkOf("t1", "talk", "C2")
		if err := e.O.PutLink(ctx(t), moved); err != nil {
			t.Fatal(err)
		}
		if l := agents(); len(l) != 0 {
			t.Fatalf("another channel kept the agents: %v", l)
		}
		// a link that is removed takes the list with it
		write(two...)
		if err := errors.Join(e.O.DeleteLink(ctx(t), "t1", "talk"), e.O.PutLink(ctx(t), moved)); err != nil {
			t.Fatal(err)
		}
		if l := agents(); len(l) != 0 {
			t.Fatalf("a removed link kept the agents: %v", l)
		}
		if l, err := e.P.AgentsOf(ctx(t), "t2", "talk"); err != nil || len(l) != 0 {
			t.Fatalf("another organization sees %v, %v", l, err)
		}
	})

	t.Run("a code works once", func(t *testing.T) {
		e := setup(t)
		c := core.ConnectCode{CodeHash: "h1", Tenant: "t1", Team: "T1", SlackUser: "U1", SealedReply: []byte("sealed"), ExpiresAt: at}
		if err := e.P.SaveCode(ctx(t), c); err != nil {
			t.Fatal(err)
		}
		got, err := e.P.Code(ctx(t), "h1")
		got.ExpiresAt = got.ExpiresAt.UTC()
		if err != nil || !reflect.DeepEqual(got, c) {
			t.Fatalf("Code = %+v, %v", got, err)
		}
		var wg sync.WaitGroup
		won := make(chan error, 8)
		for range 8 {
			wg.Go(func() { _, err := e.P.TakeCode(ctx(t), "h1"); won <- err })
		}
		wg.Wait()
		close(won)
		n := 0
		for err := range won {
			switch {
			case err == nil:
				n++
			case !errors.Is(err, core.ErrNotFound):
				t.Fatal(err)
			}
		}
		if n != 1 {
			t.Fatalf("%d of 8 took the code", n)
		}
		// a new code of the same person ends the one before it
		_ = e.P.SaveCode(ctx(t), c)
		c.CodeHash, c.SealedReply = "h2", nil
		if err := e.P.SaveCode(ctx(t), c); err != nil {
			t.Fatal(err)
		}
		if _, err := e.P.Code(ctx(t), "h1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("the old code still works: %v", err)
		}
		if n, err := e.P.PruneCodes(ctx(t), at); n != 0 || err != nil {
			t.Fatalf("PruneCodes at the expiry = %d, %v", n, err)
		}
		if n, err := e.P.PruneCodes(ctx(t), at.Add(time.Second)); n != 1 || err != nil {
			t.Fatalf("PruneCodes after = %d, %v", n, err)
		}
		c.Tenant = "nobody"
		if err := e.P.SaveCode(ctx(t), c); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("a code of an unknown organization = %v", err)
		}
	})

	t.Run("everything goes with the organization", func(t *testing.T) {
		e := setup(t)
		put(t, e, person("U1", "dana", at))
		_ = e.P.SaveCode(ctx(t), core.ConnectCode{CodeHash: "h", Tenant: "t1", Team: "T1", SlackUser: "U1", ExpiresAt: at})
		_ = set(t, e, core.TalkAll, at)
		if err := e.O.Delete(ctx(t), "t1"); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(e.O.Put(ctx(t), orgOf("t1", "T1")), e.O.PutLink(ctx(t), linkOf("t1", "talk", "C1"))); err != nil {
			t.Fatal(err)
		}
		list, err := e.P.PeopleOf(ctx(t), "t1", "T1")
		_, codeErr := e.P.Code(ctx(t), "h")
		if err != nil || len(list) != 0 || !errors.Is(codeErr, core.ErrNotFound) || talk(t, e).Mode != core.TalkNobody {
			t.Fatalf("left after Delete: %+v, %v, %v", list, codeErr, talk(t, e))
		}
	})
}
