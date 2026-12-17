package core_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

func TestLinksCheck(t *testing.T) {
	conv := core.NewFakeConversations("b")
	conv.Add("statefs")
	conv.Add("closed")
	conv.Deny("closed", true)
	conv.Add("general")
	slack := core.NewFakeSlack(t0)
	for _, ch := range []core.Channel{
		{ID: "CPUB", Name: "statefs", Member: true},
		{ID: "CPRIV", Name: "p", Private: true, Member: true},
		{ID: "CPOUT", Name: "q", Private: true},
		{ID: "CDM", IM: true, Private: true, Member: true},
		{ID: "CGM", MPIM: true, Private: true, Member: true},
		{ID: "CSHARED", ExtShared: true, Member: true},
		{ID: "CARCH", Archived: true, Member: true},
		{ID: "COUT", Name: "out"},
	} {
		slack.AddChannel(ch)
	}
	k := core.NewLinks(conv, slack)

	cases := []struct {
		name string
		l    core.Link
		want error
	}{
		{"public", core.Link{Conversation: "statefs", Channel: "CPUB"}, nil},
		{"no such conversation", core.Link{Conversation: "nope", Channel: "CPUB"}, core.ErrNotFound},
		{"no access", core.Link{Conversation: "closed", Channel: "CPUB"}, core.ErrNoAccess},
		{"no such channel", core.Link{Conversation: "statefs", Channel: "CNO"}, core.ErrNotFound},
		{"private, with the bot in it", core.Link{Conversation: "statefs", Channel: "CPRIV"}, nil},
		{"private, without the bot", core.Link{Conversation: "statefs", Channel: "CPOUT"}, core.ErrNotMember},
		{"direct message", core.Link{Conversation: "statefs", Channel: "CDM"}, core.ErrDirectMessage},
		{"group message", core.Link{Conversation: "statefs", Channel: "CGM"}, core.ErrDirectMessage},
		{"shared", core.Link{Conversation: "statefs", Channel: "CSHARED"}, core.ErrSharedChannel},
		{"archived", core.Link{Conversation: "statefs", Channel: "CARCH"}, core.ErrArchived},
		{"bot not in it", core.Link{Conversation: "statefs", Channel: "COUT"}, core.ErrNotMember},
	}
	for _, c := range cases {
		got, err := k.Check(context.Background(), c.l)
		if c.want == nil {
			if err != nil || got.ConversationID == "" {
				t.Errorf("%s: %+v, %v", c.name, got, err)
			}
			continue
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestLinksAreCheckedAgain(t *testing.T) {
	conv := core.NewFakeConversations("b")
	conv.Add("statefs")
	slack := core.NewFakeSlack(t0)
	slack.AddChannel(core.Channel{ID: "C1", Member: true})
	k := core.NewLinks(conv, slack)
	l := core.Link{Conversation: "statefs", Channel: "C1"}
	if _, err := k.Check(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	// The channel turns private, then shared, and the grant is taken away.
	slack.AddChannel(core.Channel{ID: "C1", Private: true, Member: true})
	if _, err := k.Check(context.Background(), l); err != nil {
		t.Fatalf("a channel that turned private with the bot in it: %v", err)
	}
	slack.AddChannel(core.Channel{ID: "C1", ExtShared: true, Member: true})
	if _, err := k.Check(context.Background(), l); !errors.Is(err, core.ErrSharedChannel) {
		t.Fatalf("%v", err)
	}
	slack.AddChannel(core.Channel{ID: "C1", Member: true})
	conv.Deny("statefs", true)
	if _, err := k.Check(context.Background(), l); !errors.Is(err, core.ErrNoAccess) {
		t.Fatalf("%v", err)
	}
	conv.Deny("statefs", false)
	if _, err := k.Check(context.Background(), l); err != nil {
		t.Fatalf("a link that is fine again: %v", err)
	}
}

func TestReason(t *testing.T) {
	cases := map[error]string{
		core.ErrDirectMessage: "direct_message", core.ErrPrivateChannel: "private", core.ErrSharedChannel: "shared",
		core.ErrArchived: "archived", core.ErrNotMember: "not_member", core.ErrNoAccess: "no_access",
		core.ErrNotFound: "not_found", errors.New("x"): "error",
	}
	for err, want := range cases {
		if got := core.Reason(err); got != want {
			t.Errorf("Reason(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestRegistrar(t *testing.T) {
	ctx := context.Background()
	keys := &core.FakeKeyStore{}
	en := &core.FakeEnroller{Username: "slack-gateway", URL: "u"}
	keygen := func() ([]byte, []byte, error) { return []byte("identity"), []byte("pub"), nil }
	reg := core.NewRegistrar(en, keys, keygen)

	name, created, err := reg.Register(ctx, "u")
	if err != nil || !created || name != "slack-gateway" {
		t.Fatalf("Register = %q, %v, %v", name, created, err)
	}
	if len(en.Caps) != 1 || len(en.Caps[0]) != 2 || en.Caps[0][0] != "read" || en.Caps[0][1] != "write" {
		t.Fatalf("caps %v: the bridge asks for read and write and nothing else", en.Caps)
	}
	if string(en.Keys[0]) != "pub" {
		t.Fatal("the public key was not enrolled")
	}
	if id, ok, _ := keys.Load(ctx); !ok || string(id) != "identity" {
		t.Fatal("the identity was not stored")
	}
	// A second run does nothing, and does not spend a URL.
	if _, created, err := reg.Register(ctx, "u2"); err != nil || created {
		t.Fatalf("second Register = %v, %v", created, err)
	}
}

func TestRegistrarFailures(t *testing.T) {
	ctx := context.Background()
	good := func() ([]byte, []byte, error) { return []byte("i"), []byte("p"), nil }
	boom := errors.New("boom")

	if _, _, err := core.NewRegistrar(&core.FakeEnroller{URL: "u"}, &core.FakeKeyStore{LoadErr: boom}, good).Register(ctx, "u"); !errors.Is(err, boom) {
		t.Errorf("load: %v", err)
	}
	bad := func() ([]byte, []byte, error) { return nil, nil, boom }
	if _, _, err := core.NewRegistrar(&core.FakeEnroller{URL: "u"}, &core.FakeKeyStore{}, bad).Register(ctx, "u"); !errors.Is(err, boom) {
		t.Errorf("keygen: %v", err)
	}
	keys := &core.FakeKeyStore{}
	if _, _, err := core.NewRegistrar(&core.FakeEnroller{URL: "u"}, keys, good).Register(ctx, "wrong"); err == nil {
		t.Error("enroll")
	}
	if _, ok, _ := keys.Load(ctx); ok {
		t.Error("an identity was stored after a failed enrollment")
	}
	if _, _, err := core.NewRegistrar(&core.FakeEnroller{URL: "u"}, &core.FakeKeyStore{SaveErr: boom}, good).Register(ctx, "u"); !errors.Is(err, boom) {
		t.Errorf("save: %v", err)
	}
}

func TestLoadState(t *testing.T) {
	ctx := context.Background()
	clock := core.NewFakeClock(t0)
	j := core.NewFakeJournal()
	recent := core.TSOf(t0.Add(-time.Hour))
	old := core.TSOf(t0.Add(-31 * 24 * time.Hour))
	_ = j.Record(ctx, []core.JournalEntry{
		{Type: core.EntryOut, Conversation: "a", Channel: "C1", Position: 5},
		{Type: core.EntryOut, Conversation: "a", Channel: "C1", Position: 9},
		{Type: core.EntryIn, Conversation: "a", Channel: "C1", TS: "1.1"},
		{Type: core.EntryIn, Conversation: "a", Channel: "C1", TS: recent},
		{Type: core.EntryPair, Conversation: "a", Channel: "C1", EventID: "E1", TS: recent, Dir: core.DirOut},
		{Type: core.EntryPair, Conversation: "a", Channel: "C1", EventID: "E2", TS: old, Dir: core.DirOut},
		{Type: core.EntryPair, Conversation: "a", Channel: "C1", EventID: "E3", TS: "garbage", Dir: core.DirOut},
		{Type: core.EntryPair, Conversation: "a", Channel: "C1", EventID: "E1", TS: recent, Dir: core.DirOut}, // a repeat
		{Type: "something-new"},
	})
	s, err := core.LoadState(ctx, j, 0, 0, 0, clock)
	if err != nil {
		t.Fatal(err)
	}
	l := core.Link{Conversation: "a", Channel: "C1"}
	if pos, ok := s.OutCursor(l); !ok || pos != 9 {
		t.Fatalf("out %d %v: the last cursor wins", pos, ok)
	}
	if ts, ok := s.InCursor(l); !ok || ts != recent {
		t.Fatalf("in %q %v", ts, ok)
	}
	if s.Pairs() != 1 {
		t.Fatalf("pairs %d: old and broken ones are not kept", s.Pairs())
	}
	if _, ok := s.OutCursor(core.Link{Conversation: "b", Channel: "C1"}); ok {
		t.Fatal("a cursor for another link")
	}

	// The journal cannot be read.
	if _, err := core.LoadState(ctx, failingJournal{}, 0, 0, 0, clock); err == nil {
		t.Fatal("LoadState hid the journal's error")
	}
}

type failingJournal struct{ core.Journal }

func (failingJournal) Load(context.Context, func(core.JournalEntry) error) error {
	return errors.New("no journal")
}

func TestStateBoundsItsPairs(t *testing.T) {
	clock := core.NewFakeClock(t0)
	s := core.NewState(3, time.Hour, clock)
	for i := 0; i < 5; i++ {
		s.Add(core.Pair{EventID: string(rune('a' + i)), Channel: "C1", TS: core.TSOf(t0.Add(-time.Duration(i) * time.Second)), Dir: core.DirOut})
	}
	if s.Pairs() != 3 {
		t.Fatalf("pairs %d, want the bound 3", s.Pairs())
	}
	if _, _, ok := s.Root("a"); ok {
		t.Fatal("the oldest pair is kept")
	}
	if _, _, ok := s.Root("e"); !ok {
		t.Fatal("the newest pair is gone")
	}
	// A pair outside the window is not kept, a repeat is not added twice.
	s.Add(core.Pair{EventID: "x", Channel: "C1", TS: core.TSOf(t0.Add(-2 * time.Hour))})
	if _, _, ok := s.Root("x"); ok {
		t.Fatal("a pair outside the window")
	}
	s.Add(core.Pair{EventID: "e", Channel: "C1", TS: core.TSOf(t0.Add(-4 * time.Second))})
	if s.Pairs() != 3 {
		t.Fatal("a repeat was added")
	}
	// One event, two messages (it was sent twice): the newer pair stays
	// reachable after the older one is evicted.
	s2 := core.NewState(2, time.Hour, clock)
	s2.Add(core.Pair{EventID: "same", Channel: "C1", TS: "1765000000.000001"})
	s2.Add(core.Pair{EventID: "same", Channel: "C1", TS: "1765000000.000002"})
	s2.Add(core.Pair{EventID: "other", Channel: "C1", TS: "1765000000.000003"})
	if _, ts, ok := s2.Root("same"); !ok || ts != "1765000000.000002" {
		t.Fatalf("Root = %q %v", ts, ok)
	}
}

func TestStateThreads(t *testing.T) {
	clock := core.NewFakeClock(t0)
	s := core.NewState(0, 0, clock)
	l := core.Link{Conversation: "a", Channel: "C1"}
	recent := core.TSOf(t0.Add(-time.Hour))
	recent2 := core.TSOf(t0.Add(-time.Minute))
	old := core.TSOf(t0.Add(-8 * 24 * time.Hour))
	s.Add(core.Pair{EventID: "r1", Channel: "C1", TS: recent})
	s.Add(core.Pair{EventID: "r2", Channel: "C1", TS: recent2})
	s.Add(core.Pair{EventID: "reply", Channel: "C1", TS: recent2 + "1", ThreadTS: recent})
	s.Add(core.Pair{EventID: "elsewhere", Channel: "C2", TS: recent})
	s.Add(core.Pair{EventID: "old", Channel: "C1", TS: old})
	got := s.Threads(l)
	if len(got) != 2 || got[0].EventID != "r1" || got[1].EventID != "r2" {
		t.Fatalf("threads %+v", got)
	}
	if _, ok := s.Post("C1", recent); !ok {
		t.Fatal("Post")
	}
	if _, _, ok := s.Root("reply"); !ok {
		t.Fatal("Root of a reply")
	}
	if ch, ts, _ := s.Root("reply"); ch != "C1" || ts != recent {
		t.Fatalf("a reply's root is its thread: %s %s", ch, ts)
	}
	s.SetOutCursor(l, 4)
	s.SetInCursor(l, "9.9")
	if v, _ := s.OutCursor(l); v != 4 {
		t.Fatal("out")
	}
	if v, _ := s.InCursor(l); v != "9.9" {
		t.Fatal("in")
	}
}

// joiningSlack is a FakeSlack that can join a channel (conversations.join).
type joiningSlack struct {
	*core.FakeSlack
	joined []string
	err    error
}

func (s *joiningSlack) Join(_ context.Context, channel string) error {
	s.joined = append(s.joined, channel)
	if s.err != nil {
		return s.err
	}
	s.FakeSlack.AddChannel(core.Channel{ID: channel, Name: "out", Member: true})
	return nil
}

func TestLinksJoinTheChannelOfANewLink(t *testing.T) {
	ctx := context.Background()
	conv := core.NewFakeConversations("b")
	conv.Add("statefs")
	newSlack := func() *joiningSlack {
		s := &joiningSlack{FakeSlack: core.NewFakeSlack(t0)}
		s.AddChannel(core.Channel{ID: "COUT", Name: "out"})
		s.AddChannel(core.Channel{ID: "CPRIV", Name: "p", Private: true})
		return s
	}
	l := core.Link{Conversation: "statefs", Channel: "COUT"}

	t.Run("the bot joins when it is not a member", func(t *testing.T) {
		s := newSlack()
		k := core.NewLinks(conv, s).WithJoin()
		if _, err := k.Check(ctx, l); err != nil {
			t.Fatalf("Check = %v, want the link to run after the join", err)
		}
		if len(s.joined) != 1 || s.joined[0] != "COUT" {
			t.Fatalf("joined %v", s.joined)
		}
		if _, err := k.Check(ctx, l); err != nil || len(s.joined) != 1 {
			t.Fatalf("the second check: %v, joins %v", err, s.joined)
		}
	})
	t.Run("a failed join leaves not_member", func(t *testing.T) {
		s := newSlack()
		s.err = errors.New("missing_scope")
		k := core.NewLinks(conv, s).WithJoin()
		if _, err := k.Check(ctx, l); !errors.Is(err, core.ErrNotMember) {
			t.Fatalf("Check = %v, want ErrNotMember", err)
		}
		if _, err := k.Check(ctx, l); !errors.Is(err, core.ErrNotMember) || len(s.joined) != 1 {
			t.Fatalf("a failed join is tried once for each channel: %v, joins %v", err, s.joined)
		}
	})
	t.Run("without WithJoin the bot never joins", func(t *testing.T) {
		s := newSlack()
		if _, err := core.NewLinks(conv, s).Check(ctx, l); !errors.Is(err, core.ErrNotMember) || len(s.joined) != 0 {
			t.Fatalf("Check = %v, joins %v", err, s.joined)
		}
	})
	t.Run("a private channel is never joined", func(t *testing.T) {
		s := newSlack()
		k := core.NewLinks(conv, s).WithJoin()
		if _, err := k.Check(ctx, core.Link{Conversation: "statefs", Channel: "CPRIV"}); !errors.Is(err, core.ErrNotMember) || len(s.joined) != 0 {
			t.Fatalf("Check = %v, joins %v", err, s.joined)
		}
	})
	t.Run("a Slack that cannot join leaves not_member", func(t *testing.T) {
		s := core.NewFakeSlack(t0)
		s.AddChannel(core.Channel{ID: "COUT", Name: "out"})
		if _, err := core.NewLinks(conv, s).WithJoin().Check(ctx, l); !errors.Is(err, core.ErrNotMember) {
			t.Fatalf("Check = %v, want ErrNotMember", err)
		}
	})
}
