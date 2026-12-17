package core_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// desk makes another desk on the same world: another process of the gateway,
// or one with another Slack. Its background waits until let is closed.
func (w *deskWorld) deskWith(slack core.SlackPeople, let chan struct{}) *core.PeopleDesk {
	return core.NewPeopleDesk(w.orgs, w.people, w.sealer, slack, w.admins, w.replies, func(code, _ string) string { return code }, heldClock{w.clock, let})
}

func (w *deskWorld) selects(ids ...string) error {
	people := make([]core.TalkPerson, len(ids))
	for i, id := range ids {
		people[i].SlackUser = id
	}
	return w.desk.SetPermissions(bg, acmeAdmin, "talk", map[string]core.PermissionChange{core.PermTalk: {Mode: core.TalkSelected, People: people}})
}

// failing is Slack that cannot answer for some people.
type failing struct {
	core.SlackPeople
	ids map[string]error
}

func (f failing) User(ctx context.Context, bot, team, id string) (core.SlackUser, error) {
	if err := f.ids[id]; err != nil {
		return core.SlackUser{}, err
	}
	return f.SlackPeople.User(ctx, bot, team, id)
}

func TestProcessesShareThePaceOfSlack(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	held := make(chan struct{})
	for range 2 {
		d := w.deskWith(w.slack, held).WithNamesPerMinute(core.NamesPerMinute / 2)
		for range 3 {
			if _, _, err := d.Search(bg, acmeAdmin, "talk", "person"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := w.slack.Lookups(); got != core.NamesPerMinute {
		t.Fatalf("two processes read %d names in a minute, want %d together", got, core.NamesPerMinute)
	}
}

func TestAPartialAnswerSaysSo(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	w.desk = w.deskWith(w.slack, make(chan struct{}))
	if got, loading, err := w.desk.Search(bg, acmeAdmin, "talk", "9"); err != nil || len(got) == 0 || !loading {
		t.Fatalf("a part of the names: %d people, loading %v, %v", len(got), loading, err)
	}
	w = newDesk(t)
	if got, loading, err := w.desk.Search(bg, acmeAdmin, "talk", "dana"); err != nil || len(got) == 0 || loading {
		t.Fatalf("all names are read: %d people, loading %v, %v", len(got), loading, err)
	}
}

func TestAPersonNamedByIDIsReadAtOnce(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	w.desk = w.deskWith(w.slack, make(chan struct{}))
	if _, err := w.search("talk", "person"); err != nil {
		t.Fatal(err)
	}
	spent := w.slack.Lookups()
	if got, loading, err := w.desk.Search(bg, acmeAdmin, "talk", "ux00250"); err != nil || len(got) != 1 || got[0].ID != "UX00250" || loading {
		t.Fatalf("an exact id in a minute that is spent: %+v, loading %v, %v", got, loading, err)
	}
	if err := w.selects("UX00251"); err != nil {
		t.Fatalf("to select a person in a minute that is spent: %v", err)
	}
	if got := w.slack.Lookups() - spent; got != 2 {
		t.Errorf("%d names were read for two people", got)
	}
	// This has a limit too: Slack's own is near.
	for i := range 30 {
		_, _ = w.search("talk", fmt.Sprintf("ux%05d", 260+i))
	}
	if got := w.slack.Lookups(); got != core.NamesPerMinute+core.NamesPerMinute/8 {
		t.Errorf("%d names were read in one minute", got)
	}
}

func TestABotIsNeverSelected(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	w.slack.People = append(w.slack.People, core.SlackUser{ID: "UZBOT", Name: "zbot", Outside: true})
	w.slack.In["C1"] = append(w.slack.In["C1"], "UZBOT")
	w.desk = w.deskWith(w.slack, make(chan struct{}))
	_, _ = w.search("talk", "person")
	if err := w.selects("UZBOT"); !errors.Is(err, core.ErrBadInput) {
		t.Errorf("a bot was selected: %v", err)
	}
	// While Slack does not say who it is, nothing is stored.
	w.slack.Set(func(f *core.FakeSlackPeople) { f.UserErr = &core.RateLimitError{After: time.Hour} })
	if err := w.selects("UX00299"); !errors.Is(err, core.ErrNamesLoading) {
		t.Errorf("a person whom Slack did not name was selected: %v", err)
	}
	if s, err := w.people.Permission(bg, "ten", "talk", core.PermTalk); err != nil || len(s.People) != 0 {
		t.Errorf("stored: %+v, %v", s, err)
	}
}

func TestAPersonWhoJustJoinedCanBeSelected(t *testing.T) {
	w := newDesk(t)
	w.slack.In = map[string][]string{"C1": {"U1"}}
	if err := w.selects("U3"); !errors.Is(err, core.ErrNotInChannel) {
		t.Fatalf("before they join: %v", err)
	}
	w.slack.In["C1"] = []string{"U1", "U3"}
	w.clock.Advance(time.Minute)
	if err := w.selects("U3"); err != nil {
		t.Errorf("a minute after they joined: %v", err)
	}
}

func TestOneMemberWhomSlackCannotAnswerFor(t *testing.T) {
	w := newDesk(t)
	w.roomOf(20)
	down := errors.New("slack users.info: internal_error")
	w.desk = w.deskWith(failing{w.slack, map[string]error{"UX00003": down}}, make(chan struct{}))
	for range 3 {
		if got, err := w.search("talk", "person 00001"); err != nil || len(got) != 1 {
			t.Fatalf("the others: %+v, %v", got, err)
		}
		w.clock.Advance(4 * time.Minute)
	}
	// Slack does not work at all: an error, after few calls.
	w = newDesk(t)
	w.roomOf(300)
	w.slack.UserErr = down
	if _, err := w.search("talk", "person"); !errors.Is(err, down) || w.slack.Lookups() > 20 {
		t.Fatalf("Slack is down: %v after %d calls", err, w.slack.Lookups())
	}
}

// A search that a person gave up does not wait for another one.
func TestASearchEndsWithItsRequest(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	asked, let := make(chan struct{}, 100), make(chan struct{})
	d := w.deskWith(slow{w.slack, asked, let}, make(chan struct{}))
	done := make(chan struct{})
	go func() { defer close(done); _, _, _ = d.Search(bg, acmeAdmin, "talk", "person") }()
	<-asked
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, _, err := d.Search(ctx, acmeAdmin, "talk", "person"); !errors.Is(err, context.Canceled) {
		t.Errorf("a search that ended = %v", err)
	}
	close(let)
	<-done
}

type slow struct {
	core.SlackPeople
	asked, let chan struct{}
}

func (s slow) User(ctx context.Context, bot, team, id string) (core.SlackUser, error) {
	s.asked <- struct{}{}
	<-s.let
	return s.SlackPeople.User(ctx, bot, team, id)
}

// Many workspaces: the background of one still reads at its pace, and ends.
func TestManyWorkspacesDoNotDisturbTheBackground(t *testing.T) {
	w := newDesk(t)
	w.roomOf(300)
	w.slack.In["C2"] = []string{"U1"}
	let := make(chan struct{})
	w.desk = w.deskWith(w.slack, let)
	if _, err := w.search("talk", "zzz"); !errors.Is(err, core.ErrNamesLoading) {
		t.Fatal(err)
	}
	for i := range 250 {
		o := core.Org{Tenant: fmt.Sprintf("t%03d", i), TenantSlug: fmt.Sprintf("s%03d", i), TeamID: fmt.Sprintf("TX%03d", i), State: core.OrgConnected}
		o.SealedBotToken, _ = w.sealer.Seal(o.Tenant, core.FieldBotToken, []byte("xoxb-a"))
		if err := errors.Join(w.orgs.Put(bg, o), w.orgs.PutLink(bg, core.LinkRecord{Tenant: o.Tenant, Conversation: "talk", Channel: "C2"})); err != nil {
			t.Fatal(err)
		}
		if _, _, err := w.desk.Search(bg, core.Principal{Tenant: o.Tenant, Username: "a"}, "talk", "zzz"); err != nil {
			t.Fatal(err)
		}
	}
	close(let)
	deadline := time.Now().Add(5 * time.Second)
	for w.slack.Lookups() < 550 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got, err := w.search("talk", "person 00150"); err != nil || len(got) != 1 {
		t.Errorf("after the background: %+v, %v", got, err)
	}
	if n := len(w.clock.Sleeps()); w.slack.Lookups() != 550 || n > 10 {
		t.Errorf("%d names were read, want 550; the background waited %d times", w.slack.Lookups(), n)
	}
}
