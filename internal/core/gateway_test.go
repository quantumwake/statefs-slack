package core_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

func TestFakeOrgsConformance(t *testing.T) {
	coretest.Orgs(t, func(t *testing.T) coretest.OrgsEnv { return coretest.OrgsEnv{O: core.NewFakeOrgs()} })
}

func TestFakeSealerConformance(t *testing.T) {
	coretest.Sealer(t, func(t *testing.T) coretest.SealerEnv {
		return coretest.SealerEnv{
			S: core.NewFakeSealer("k1"), Other: core.NewFakeSealer("other"),
			Rotated: func() core.Sealer { return core.NewFakeSealer("k2", "k1") },
		}
	})
}

func TestFakeAdminsConformance(t *testing.T) {
	coretest.Admins(t, func(t *testing.T) coretest.AdminsEnv {
		f := core.NewFakeAdmins()
		want := core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "dana", IsAdmin: true, Caps: []string{"read", "write", "manage"}}
		f.Allow("admin-token", want)
		f.Allow("member-token", core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "sam", Caps: []string{"read", "write"}})
		f.Allow("nomanage-token", core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "dana", IsAdmin: true, Caps: []string{"read"}})
		members := []core.Member{{Username: "dana", Kind: "person", IsAdmin: true}, {Username: "slack-gateway-acme", Kind: "service"}}
		for _, m := range members {
			f.Seat("t1", m)
		}
		f.Seat("t2", core.Member{Username: "eve", Kind: "person", IsAdmin: true})
		return coretest.AdminsEnv{A: f, Admin: "admin-token", Want: want, Member: "member-token", NoManage: "nomanage-token", Members: members}
	})
}

func TestFakeRevokerConformance(t *testing.T) {
	coretest.KeyRevoker(t, func(t *testing.T) coretest.KeyRevokerEnv {
		f := &core.FakeRevoker{Bearer: "admin-token"}
		return coretest.KeyRevokerEnv{R: f, Bearer: "admin-token", Bad: "member-token", Identity: []byte(`{"key":1}`), Other: []byte(`{"key":2}`), Held: f.Held}
	})
}

func TestFakeBridgeKeyConformance(t *testing.T) {
	coretest.BridgeKey(t, func(t *testing.T) coretest.BridgeKeyEnv { return coretest.BridgeKeyEnv{New: core.NewFakeBridgeKey} })
}

func TestFakeSlackCheckConformance(t *testing.T) {
	coretest.SlackCheck(t, func(t *testing.T) coretest.SlackCheckEnv {
		f := &core.FakeSlackCheck{
			Bot: "xoxb-1", App: "xapp-1", Team: core.TeamInfo{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT"},
			Chans: []core.Channel{
				{ID: "C1", Name: "general", Member: true}, {ID: "C2", Name: "random"},
				{ID: "G1", Name: "secret", Private: true, Member: true}, {ID: "G2", Name: "hidden", Private: true}, {ID: "C9", Name: "old", Archived: true, Member: true},
			},
		}
		return coretest.SlackCheckEnv{
			C: f, Bot: "xoxb-1", App: "xapp-1", Team: f.Team,
			In:  []core.Channel{{ID: "C1", Name: "general", Member: true}, {ID: "G1", Name: "secret", Private: true, Member: true}},
			Out: "C2", Hidden: "G2",
			SocketOff: func() { f.SocketOff = true },
		}
	})
}

// gateway is Connect and LinkAdmin on the fakes, for one organization.
type gateway struct {
	orgs    *core.FakeOrgs
	sealer  *core.FakeSealer
	check   *core.FakeSlackCheck
	enroll  *core.FakeEnroller
	admins  *core.FakeAdmins
	connect *core.Connect
	links   *core.LinkAdmin
	clock   *core.FakeClock
	who     core.Principal
}

func newGateway(t *testing.T) *gateway {
	t.Helper()
	g := &gateway{
		orgs: core.NewFakeOrgs(), sealer: core.NewFakeSealer("k1"),
		check: &core.FakeSlackCheck{
			Bot: "xoxb-1", App: "xapp-1", Team: core.TeamInfo{TeamID: "T1", TeamName: "Acme", BotUserID: "U0BOT"},
			Chans: []core.Channel{{ID: "C1", Name: "support", Member: true}, {ID: "C2", Name: "random"}, {ID: "G1", Name: "secret", Private: true, Member: true}, {ID: "G2", Name: "hidden", Private: true},
				{ID: "CSH", Name: "shared", Member: true, ExtShared: true}, {ID: "D1", IM: true, Member: true}},
		},
		enroll: &core.FakeEnroller{Username: core.BridgeUsername("acme"), URL: "https://d.example/enroll#en_1"},
		clock:  core.NewFakeClock(t0),
		who:    core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "dana", IsAdmin: true, Caps: []string{"manage"}},
		admins: core.NewFakeAdmins(),
	}
	// The admin's token, and the plugin's member, as home adds it.
	g.admins.Allow("admin-token", g.who)
	g.admins.Seat("t1", core.Member{Username: "dana", Kind: "person", IsAdmin: true})
	g.admins.Seat("t1", core.Member{Username: core.BridgeUsername("acme"), Kind: "service"})
	g.connect = core.NewConnect(g.orgs, g.sealer, g.check, g.admins, g.enroll, core.NewFakeBridgeKey, g.clock)
	g.links = core.NewLinkAdmin(g.orgs, g.sealer, g.check, g.clock)
	return g
}

func (g *gateway) req() core.ConnectRequest {
	return core.ConnectRequest{BotToken: "xoxb-1", AppToken: "xapp-1", EnrollURL: "https://d.example/enroll#en_1", Bearer: "admin-token"}
}

func TestConnectSealsAndStores(t *testing.T) {
	g := newGateway(t)
	org, err := g.connect.Connect(context.Background(), g.who, g.req())
	if err != nil {
		t.Fatal(err)
	}
	if org.Tenant != "t1" || org.TenantSlug != "acme" || org.TeamID != "T1" || org.TeamName != "Acme" || org.BotUserID != "U0BOT" || org.State != core.OrgConnected || org.CreatedBy != "dana" {
		t.Fatalf("Connect = %+v", org)
	}
	for name, sealed := range map[string][]byte{"bot": org.SealedBotToken, "app": org.SealedAppToken, "identity": org.SealedIdentity} {
		for _, secret := range []string{"xoxb-1", "xapp-1", "slack-gateway-acme"} {
			if strings.Contains(string(sealed), secret) {
				t.Fatalf("the sealed %s holds %q", name, secret)
			}
		}
	}
	bot, _ := g.sealer.Open(org.Tenant, core.FieldBotToken, org.SealedBotToken)
	app, _ := g.sealer.Open(org.Tenant, core.FieldAppToken, org.SealedAppToken)
	id, _ := g.sealer.Open(org.Tenant, core.FieldIdentity, org.SealedIdentity)
	if string(bot) != "xoxb-1" || string(app) != "xapp-1" || string(id) != `{"username":"slack-gateway-acme"}` {
		t.Fatalf("opened: %q %q %q", bot, app, id)
	}
	if len(g.enroll.Keys) != 1 || !slices.Equal(g.enroll.Caps[0], []string{"read", "write"}) {
		t.Fatalf("the enrollment: keys %d caps %v; want one key with read and write, never own or manage", len(g.enroll.Keys), g.enroll.Caps)
	}
}

func TestConnectRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("tokens of the wrong shape never reach Slack", func(t *testing.T) {
		g := newGateway(t)
		g.check.Err = errors.New("Slack must not be asked")
		for _, r := range []core.ConnectRequest{
			{BotToken: "xapp-1", AppToken: "xapp-1", EnrollURL: "u"},
			{BotToken: "xoxb-1", AppToken: "xoxb-1", EnrollURL: "u"},
			{BotToken: "", AppToken: "", EnrollURL: "u"},
		} {
			if _, err := g.connect.Connect(ctx, g.who, r); !errors.Is(err, core.ErrTokenInvalid) {
				t.Errorf("Connect(%+v) = %v, want ErrTokenInvalid", r, err)
			}
		}
	})
	t.Run("an enrollment URL is required", func(t *testing.T) {
		g := newGateway(t)
		r := g.req()
		r.EnrollURL = " "
		if _, err := g.connect.Connect(ctx, g.who, r); !errors.Is(err, core.ErrBadInput) {
			t.Fatalf("Connect = %v, want ErrBadInput", err)
		}
	})
	t.Run("a token that Slack refuses spends no enrollment URL", func(t *testing.T) {
		g := newGateway(t)
		r := g.req()
		r.BotToken = "xoxb-wrong"
		if _, err := g.connect.Connect(ctx, g.who, r); !errors.Is(err, core.ErrTokenInvalid) {
			t.Fatalf("Connect = %v", err)
		}
		g.check.SocketOff = true
		if _, err := g.connect.Connect(ctx, g.who, g.req()); !errors.Is(err, core.ErrSocketModeOff) {
			t.Fatalf("Connect = %v, want ErrSocketModeOff", err)
		}
		if len(g.enroll.Keys) != 0 {
			t.Fatal("an enrollment URL was used before the tokens were checked")
		}
	})
	t.Run("a workspace of another organization", func(t *testing.T) {
		g := newGateway(t)
		if _, err := g.connect.Connect(ctx, g.who, g.req()); err != nil {
			t.Fatal(err)
		}
		other := core.Principal{Tenant: "t2", TenantSlug: "globex", Username: "eve", IsAdmin: true, Caps: []string{"manage"}}
		g.admins.Allow("globex-token", other)
		g.admins.Seat("t2", core.Member{Username: core.BridgeUsername("globex"), Kind: "service"})
		r := g.req()
		r.Bearer = "globex-token"
		r.EnrollURL = "https://d.example/enroll#en_2"
		if _, err := g.connect.Connect(ctx, other, r); !errors.Is(err, core.ErrTeamTaken) {
			t.Fatalf("Connect = %v, want ErrTeamTaken", err)
		}
		if _, err := g.orgs.Get(ctx, "t2"); !errors.Is(err, core.ErrNotFound) {
			t.Fatal("the refused organization has a record")
		}
		if len(g.enroll.Keys) != 1 {
			t.Fatal("a key was enrolled for a refused connect")
		}
	})
	t.Run("an enrollment that fails stores nothing", func(t *testing.T) {
		g := newGateway(t)
		r := g.req()
		r.EnrollURL = "https://d.example/enroll#en_spent"
		if _, err := g.connect.Connect(ctx, g.who, r); err == nil {
			t.Fatal("Connect worked with a bad enrollment URL")
		}
		if _, err := g.orgs.Get(ctx, "t1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatal("a record was stored")
		}
	})
	t.Run("store failures are answered", func(t *testing.T) {
		g := newGateway(t)
		g.orgs.Err = errors.New("db down")
		if _, err := g.connect.Connect(ctx, g.who, g.req()); err == nil {
			t.Fatal("Connect worked with the store down")
		}
	})
	t.Run("the same organization may connect again, and keeps its links", func(t *testing.T) {
		g := newGateway(t)
		if _, err := g.connect.Connect(ctx, g.who, g.req()); err != nil {
			t.Fatal(err)
		}
		if _, err := g.links.Add(ctx, g.who, "talk", "C1", nil); err != nil {
			t.Fatal(err)
		}
		g.enroll.URL = "https://d.example/enroll#en_again"
		r := g.req()
		r.EnrollURL = g.enroll.URL
		g.enroll2()
		if _, err := g.connect.Connect(ctx, g.who, r); err != nil {
			t.Fatal(err)
		}
		if links, _ := g.orgs.Links(ctx, "t1"); len(links) != 1 {
			t.Fatalf("links after a second connect: %+v", links)
		}
	})
}

// enroll2 lets the fake enroller take a new URL: its spent flag is reset
// by a new fake.
func (g *gateway) enroll2() {
	fresh := &core.FakeEnroller{Username: core.BridgeUsername("acme"), URL: g.enroll.URL}
	g.connect = core.NewConnect(g.orgs, g.sealer, g.check, g.admins, fresh, core.NewFakeBridgeKey, g.clock)
}

func TestKeygenFailure(t *testing.T) {
	g := newGateway(t)
	c := core.NewConnect(g.orgs, g.sealer, g.check, g.admins, g.enroll, func() (core.BridgeKey, error) { return nil, errors.New("no entropy") }, g.clock)
	if _, err := c.Connect(context.Background(), g.who, g.req()); err == nil {
		t.Fatal("Connect worked without a key")
	}
	c = core.NewConnect(g.orgs, g.sealer, g.check, g.admins, g.enroll, func() (core.BridgeKey, error) {
		return &core.FakeBridgeKey{Key: make([]byte, 32), Err: errors.New("disk full")}, nil
	}, g.clock)
	if _, err := c.Connect(context.Background(), g.who, g.req()); err == nil || !strings.Contains(err.Error(), "identity file") {
		t.Fatalf("Connect with an identity file that cannot be written = %v", err)
	}
}

func TestDisconnectDeletes(t *testing.T) {
	ctx := context.Background()
	g := newGateway(t)
	_, _ = g.connect.Connect(ctx, g.who, g.req())
	_, _ = g.links.Add(ctx, g.who, "talk", "C1", nil)
	if err := g.connect.Disconnect(ctx, g.who); err != nil {
		t.Fatal(err)
	}
	if st, _ := g.links.Status(ctx, "t1"); st.Connected || len(st.Links) != 0 {
		t.Fatalf("Status after Disconnect: %+v", st)
	}
	if err := g.connect.Disconnect(ctx, g.who); err != nil {
		t.Fatalf("a second Disconnect = %v, want nil", err)
	}
}

func TestLinkAdmin(t *testing.T) {
	ctx := context.Background()
	t.Run("not connected", func(t *testing.T) {
		g := newGateway(t)
		if st, err := g.links.Status(ctx, "t1"); err != nil || st.Connected {
			t.Fatalf("Status = %+v, %v", st, err)
		}
		if _, err := g.links.Channels(ctx, "t1"); !errors.Is(err, core.ErrNotConnected) {
			t.Fatalf("Channels = %v, want ErrNotConnected", err)
		}
		if _, err := g.links.Add(ctx, g.who, "talk", "C1", nil); !errors.Is(err, core.ErrNotConnected) {
			t.Fatalf("Add = %v, want ErrNotConnected", err)
		}
	})
	t.Run("a disconnected organization", func(t *testing.T) {
		g := newGateway(t)
		_, _ = g.connect.Connect(ctx, g.who, g.req())
		o, _ := g.orgs.Get(ctx, "t1")
		_ = g.orgs.SetStateIf(ctx, "t1", o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, core.OrgDisconnected, "revoked")
		if _, err := g.links.Channels(ctx, "t1"); !errors.Is(err, core.ErrNotConnected) {
			t.Fatalf("Channels = %v, want ErrNotConnected", err)
		}
		st, _ := g.links.Status(ctx, "t1")
		if st.Connected || st.Org.Reason != "revoked" {
			t.Fatalf("Status = %+v", st)
		}
	})
	t.Run("channels, add, status, remove", func(t *testing.T) {
		g := newGateway(t)
		_, _ = g.connect.Connect(ctx, g.who, g.req())
		chans, err := g.links.Channels(ctx, "t1")
		if err != nil || len(chans) != 2 || chans[0].ID != "C1" || chans[1].ID != "G1" || !chans[1].Private {
			t.Fatalf("Channels = %+v, %v; want the 2 that the bot is in and that can be linked", chans, err)
		}
		rec, err := g.links.Add(ctx, g.who, "talk", "C1", []string{"post.report"})
		if err != nil || rec.ChannelName != "support" || rec.State != core.LinkPending || rec.CreatedBy != "dana" {
			t.Fatalf("Add = %+v, %v", rec, err)
		}
		st, _ := g.links.Status(ctx, "t1")
		if !st.Connected || len(st.Links) != 1 || st.Links[0].Conversation != "talk" {
			t.Fatalf("Status = %+v", st)
		}
		if err := g.links.Remove(ctx, g.who, "talk"); err != nil {
			t.Fatal(err)
		}
		if st, _ := g.links.Status(ctx, "t1"); len(st.Links) != 0 {
			t.Fatalf("Status after Remove = %+v", st)
		}
	})
	t.Run("a private channel with the bot, and a public one without it, can be linked", func(t *testing.T) {
		g := newGateway(t)
		_, _ = g.connect.Connect(ctx, g.who, g.req())
		for conversation, ch := range map[string]string{"talk": "G1", "other": "C2"} {
			if rec, err := g.links.Add(ctx, g.who, conversation, ch, nil); err != nil || rec.Channel != ch || rec.ChannelName == "" {
				t.Errorf("Add(%s) = %+v, %v", ch, rec, err)
			}
		}
	})
	t.Run("bad input", func(t *testing.T) {
		g := newGateway(t)
		_, _ = g.connect.Connect(ctx, g.who, g.req())
		for _, c := range [][2]string{{"", "C1"}, {"talk", ""}, {"talk", "C 1"}} {
			if _, err := g.links.Add(ctx, g.who, c[0], c[1], nil); !errors.Is(err, core.ErrBadInput) {
				t.Errorf("Add(%q, %q) = %v, want ErrBadInput", c[0], c[1], err)
			}
		}
		if _, err := g.links.Add(ctx, g.who, "talk", "C1", []string{"post.nonsense"}); !errors.Is(err, core.ErrBadInput) {
			t.Errorf("Add with a bad kind = %v, want ErrBadInput", err)
		}
		// A private channel that the bot is not in, an unknown channel, a
		// channel shared with another workspace and a direct message.
		for _, ch := range []string{"G2", "C404", "CSH", "D1"} {
			if _, err := g.links.Add(ctx, g.who, "talk", ch, nil); !errors.Is(err, core.ErrNotFound) {
				t.Errorf("Add(%s) = %v, want ErrNotFound", ch, err)
			}
		}
		_, _ = g.links.Add(ctx, g.who, "talk", "C1", nil)
		if _, err := g.links.Add(ctx, g.who, "other", "C1", nil); !errors.Is(err, core.ErrChannelTaken) {
			t.Errorf("Add of a used channel = %v, want ErrChannelTaken", err)
		}
	})
	t.Run("await the worker's word", func(t *testing.T) {
		g := newGateway(t)
		_, _ = g.connect.Connect(ctx, g.who, g.req())
		_, _ = g.links.Add(ctx, g.who, "talk", "C1", nil)
		// nobody reports: the pending link is answered after the wait
		l, err := g.links.AwaitLink(ctx, "t1", "talk", 2*time.Second)
		if err != nil || l.State != core.LinkPending {
			t.Fatalf("AwaitLink = %+v, %v; want pending", l, err)
		}
		_ = g.orgs.SetLinkState(ctx, "t1", "talk", core.LinkRefused, "not_member")
		l, err = g.links.AwaitLink(ctx, "t1", "talk", 2*time.Second)
		if err != nil || l.State != core.LinkRefused || l.Reason != "not_member" {
			t.Fatalf("AwaitLink = %+v, %v; want refused", l, err)
		}
		if _, err := g.links.AwaitLink(ctx, "t1", "gone", time.Second); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("AwaitLink of an unknown link = %v", err)
		}
		g.orgs.Err = errors.New("db down")
		if _, err := g.links.AwaitLink(ctx, "t1", "talk", time.Second); err == nil {
			t.Fatal("AwaitLink with the store down worked")
		}
		g.orgs.Err = nil
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_ = g.orgs.SetLinkState(ctx, "t1", "talk", core.LinkPending, "")
		if _, err := g.links.AwaitLink(cctx, "t1", "talk", time.Hour); err == nil {
			t.Fatal("AwaitLink did not stop with its context")
		}
	})
}

func TestLinkRecordLink(t *testing.T) {
	r := core.LinkRecord{Conversation: "talk", ConversationID: "id", Channel: "C1", Kinds: []string{"all"}}
	if got := r.Link(); got.Conversation != "talk" || got.ConversationID != "id" || got.Channel != "C1" || !slices.Equal(got.Kinds, []string{"all"}) {
		t.Fatalf("Link() = %+v", got)
	}
}

func TestFakeFailures(t *testing.T) {
	ctx := context.Background()
	f := core.NewFakeOrgs()
	f.Err = errors.New("down")
	if f.Put(ctx, core.Org{}) == nil || f.SetStateIf(ctx, "t", nil, nil, nil, "", "") == nil || f.Delete(ctx, "t") == nil ||
		f.PutLink(ctx, core.LinkRecord{}) == nil || f.SetLinkState(ctx, "t", "c", "", "") == nil || f.DeleteLink(ctx, "t", "c") == nil {
		t.Fatal("a down store answered nil")
	}
	if _, err := f.Get(ctx, "t"); err == nil {
		t.Fatal("Get")
	}
	if _, err := f.ByTeam(ctx, "t"); err == nil {
		t.Fatal("ByTeam")
	}
	if _, err := f.Links(ctx, "t"); err == nil {
		t.Fatal("Links")
	}
	if _, err := f.All(ctx); err == nil {
		t.Fatal("All")
	}
	if _, err := f.Watch(ctx); err == nil {
		t.Fatal("Watch")
	}
	c := &core.FakeSlackCheck{Err: errors.New("down")}
	if _, err := c.BotChannels(ctx, ""); err == nil {
		t.Fatal("BotChannels")
	}
}

func TestStatusAndChannelsFailWhenTheStoreFails(t *testing.T) {
	ctx := context.Background()
	g := newGateway(t)
	_, _ = g.connect.Connect(ctx, g.who, g.req())
	g.orgs.SetErr(errors.New("down"))
	if _, err := g.links.Status(ctx, "t1"); err == nil {
		t.Fatal("Status with the store down worked")
	}
	if _, err := g.links.Channels(ctx, "t1"); err == nil || errors.Is(err, core.ErrNotConnected) {
		t.Fatalf("Channels with the store down = %v", err)
	}
	if _, err := g.links.Add(ctx, g.who, "talk", "C1", nil); err == nil {
		t.Fatal("Add with the store down worked")
	}
	g.orgs.SetErr(nil)
	// Links fail while the record is readable.
	f := &linksFail{FakeOrgs: g.orgs}
	a := core.NewLinkAdmin(f, g.sealer, g.check, g.clock)
	if _, err := a.Status(ctx, "t1"); err == nil {
		t.Fatal("Status with unreadable links worked")
	}
	if _, err := a.Add(ctx, g.who, "talk", "C1", nil); err == nil {
		t.Fatal("Add with unreadable links worked")
	}
	// A sealed token that does not open.
	org, _ := g.orgs.Get(ctx, "t1")
	org.SealedBotToken = []byte("garbage")
	_ = g.orgs.Put(ctx, org)
	if _, err := g.links.Channels(ctx, "t1"); err == nil {
		t.Fatal("Channels worked with a bot token that does not open")
	}
}

type linksFail struct{ *core.FakeOrgs }

func (linksFail) Links(context.Context, string) ([]core.LinkRecord, error) {
	return nil, errors.New("links down")
}

func TestAddingTheSameLinkAgainChangesNothing(t *testing.T) {
	ctx := context.Background()
	g := newGateway(t)
	_, _ = g.connect.Connect(ctx, g.who, g.req())
	if _, err := g.links.Add(ctx, g.who, "talk", "C1", []string{"post.report"}); err != nil {
		t.Fatal(err)
	}
	_ = g.orgs.SetLinkState(ctx, "t1", "talk", core.LinkRunning, "")
	rec, err := g.links.Add(ctx, g.who, "talk", "C1", []string{"post.report"})
	if err != nil || rec.State != core.LinkRunning {
		t.Fatalf("the same link again = %+v, %v; the worker's word on it must stand", rec, err)
	}
	// A change of kinds is a change.
	rec, _ = g.links.Add(ctx, g.who, "talk", "C1", []string{"all"})
	if rec.State != core.LinkPending {
		t.Fatalf("a link with new kinds = %+v, want pending", rec)
	}
}

func TestFakeSealerAndCheckEdges(t *testing.T) {
	s := core.NewFakeSealer()
	sealed, _ := s.Seal("t1", core.FieldBotToken, []byte("x"))
	if got, err := s.Open("t1", core.FieldBotToken, sealed); err != nil || string(got) != "x" {
		t.Fatalf("a default sealer: %q, %v", got, err)
	}
	f := &core.FakeSlackCheck{Bot: "b", App: "a"}
	if _, err := f.BotChannels(context.Background(), "wrong"); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("%v", err)
	}
	if _, err := f.Check(context.Background(), "b", "wrong"); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("%v", err)
	}
	f.Err = errors.New("down")
	if _, err := f.Check(context.Background(), "b", "a"); err == nil {
		t.Fatal("Check with an error set worked")
	}
}
