package core_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// numberedKey is a key whose identity file says which key it is, so a test
// can tell the old identity from the new.
type numberedKey struct{ n int }

func (k numberedKey) PublicKey() []byte { return []byte{byte(k.n)} }
func (k numberedKey) Identity(username string) ([]byte, error) {
	return []byte(fmt.Sprintf(`{"username":%q,"key":%d}`, username, k.n)), nil
}

// reconnecting is a gateway whose organization is connected with key 1,
// with one link, and whose Connect makes numbered keys and revokes with a
// FakeRevoker. A second admin (eve) is seated.
type reconnecting struct {
	*gateway
	revoker *core.FakeRevoker
	eve     core.Principal
}

func newReconnecting(t *testing.T) *reconnecting {
	t.Helper()
	g := newGateway(t)
	n := 0
	r := &reconnecting{gateway: g, revoker: &core.FakeRevoker{}, eve: core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "eve", IsAdmin: true, Caps: []string{"manage"}}}
	g.connect = core.NewConnect(g.orgs, g.sealer, g.check, g.admins, g.enroll, func() (core.BridgeKey, error) { n++; return numberedKey{n}, nil }, g.clock).WithRevoker(r.revoker)
	g.admins.Allow("eve-token", r.eve)
	g.admins.Seat("t1", core.Member{Username: "eve", Kind: "person", IsAdmin: true})
	g.admins.Allow("sam-token", core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "sam", Caps: []string{"read", "write"}})
	ctx := context.Background()
	if _, err := g.connect.Connect(ctx, g.who, g.req()); err != nil {
		t.Fatal(err)
	}
	if _, err := g.links.Add(ctx, g.who, "talk", "C1", []string{"post.report"}); err != nil {
		t.Fatal(err)
	}
	if err := g.orgs.SetLinkState(ctx, "t1", "talk", core.LinkRunning, ""); err != nil {
		t.Fatal(err)
	}
	return r
}

// eveReq is a second admin's request, with a fresh enrollment URL.
func (r *reconnecting) eveReq() core.ReconnectRequest {
	r.enroll.Rearm("https://d.example/enroll#en_eve")
	return core.ReconnectRequest{EnrollURL: "https://d.example/enroll#en_eve", Bearer: "eve-token"}
}

func (r *reconnecting) identity(t *testing.T) string {
	t.Helper()
	o, err := r.orgs.Get(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.sealer.Open(o.Tenant, core.FieldIdentity, o.SealedIdentity)
	if err != nil {
		t.Fatal(err)
	}
	return string(id)
}

func TestReconnectReplacesTheIdentityAndKeepsTokensAndLinks(t *testing.T) {
	for _, from := range []struct{ state, reason string }{
		{core.OrgConnected, ""},
		{core.OrgPaused, core.ReasonSponsorInactive},
		{core.OrgDisconnected, core.ReasonBridgeRemoved},
	} {
		t.Run(from.state, func(t *testing.T) {
			r := newReconnecting(t)
			ctx := context.Background()
			old, _ := r.orgs.Get(ctx, "t1")
			oldIdentity := r.identity(t)
			if from.state != core.OrgConnected {
				if err := r.orgs.SetStateIf(ctx, "t1", old.SealedBotToken, old.SealedAppToken, old.SealedIdentity, from.state, from.reason); err != nil {
					t.Fatal(err)
				}
			}

			got, err := r.connect.Reconnect(ctx, r.eve, r.eveReq())
			if err != nil {
				t.Fatal(err)
			}
			if got.Org.State != core.OrgConnected || got.Org.Reason != "" || got.Org.CreatedBy != "eve" || !got.OldKeyRevoked {
				t.Fatalf("Reconnect = %+v; want connected, no reason, eve the new sponsor, old key revoked", got)
			}
			if id := r.identity(t); id == oldIdentity || id != `{"username":"slack-gateway-acme","key":2}` {
				t.Fatalf("identity = %s, was %s: want the new key", id, oldIdentity)
			}
			now, _ := r.orgs.Get(ctx, "t1")
			bot, _ := r.sealer.Open(now.Tenant, core.FieldBotToken, now.SealedBotToken)
			app, _ := r.sealer.Open(now.Tenant, core.FieldAppToken, now.SealedAppToken)
			if string(bot) != "xoxb-1" || string(app) != "xapp-1" || now.TeamID != "T1" || now.TeamName != "Acme" || now.BotUserID != "U0BOT" {
				t.Fatalf("the Slack side changed: %q %q %+v", bot, app, now)
			}
			links, _ := r.orgs.Links(ctx, "t1")
			if len(links) != 1 || links[0].Conversation != "talk" || links[0].Channel != "C1" || links[0].State != core.LinkRunning {
				t.Fatalf("links = %+v; want the one link kept", links)
			}
			if len(r.enroll.Keys) != 2 || string(r.enroll.Keys[1]) != "\x02" {
				t.Fatalf("enrolled keys %v: want a new key", r.enroll.Keys)
			}
			if len(r.revoker.Revoked) != 1 || string(r.revoker.Revoked[0]) != oldIdentity {
				t.Fatalf("revoked %q, want the old identity %s", r.revoker.Revoked, oldIdentity)
			}
			// A bridge that still runs with the old record cannot write
			// its late state over the new one.
			if err := r.orgs.SetStateIf(ctx, "t1", old.SealedBotToken, old.SealedAppToken, old.SealedIdentity, core.OrgPaused, core.ReasonSponsorInactive); !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("a late state of the old bridge = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestReconnectKeepsTheOldKeyWhenItCannotBeRevoked(t *testing.T) {
	ctx := context.Background()
	t.Run("the directory refuses", func(t *testing.T) {
		r := newReconnecting(t)
		r.revoker.Err = errors.New("the directory refused")
		got, err := r.connect.Reconnect(ctx, r.eve, r.eveReq())
		if err != nil || got.OldKeyRevoked || got.Org.CreatedBy != "eve" {
			t.Fatalf("Reconnect = %+v, %v; want success with the old key kept", got, err)
		}
	})
	t.Run("no revoker", func(t *testing.T) {
		r := newReconnecting(t)
		c := core.NewConnect(r.orgs, r.sealer, r.check, r.admins, r.enroll, core.NewFakeBridgeKey, r.clock)
		got, err := c.Reconnect(ctx, r.eve, r.eveReq())
		if err != nil || got.OldKeyRevoked {
			t.Fatalf("Reconnect = %+v, %v", got, err)
		}
	})
}

func TestReconnectRefusals(t *testing.T) {
	ctx := context.Background()
	unchanged := func(t *testing.T, r *reconnecting, before core.Org) {
		t.Helper()
		now, _ := r.orgs.Get(ctx, "t1")
		if string(now.SealedIdentity) != string(before.SealedIdentity) || now.CreatedBy != "dana" || len(r.revoker.Revoked) != 0 {
			t.Fatalf("a refused reconnect changed the record or revoked a key: %+v", now)
		}
	}
	t.Run("not an admin", func(t *testing.T) {
		r := newReconnecting(t)
		before, _ := r.orgs.Get(ctx, "t1")
		req := r.eveReq()
		req.Bearer = "sam-token"
		if _, err := r.connect.Reconnect(ctx, core.Principal{Tenant: "t1", TenantSlug: "acme", Username: "sam"}, req); !errors.Is(err, core.ErrNotAdmin) {
			t.Fatalf("Reconnect = %v, want ErrNotAdmin", err)
		}
		if len(r.enroll.Keys) != 1 {
			t.Fatal("a refused reconnect spent the enrollment URL")
		}
		unchanged(t, r, before)
	})
	t.Run("another organization", func(t *testing.T) {
		r := newReconnecting(t)
		before, _ := r.orgs.Get(ctx, "t1")
		other := core.Principal{Tenant: "t2", TenantSlug: "globex", Username: "zed", IsAdmin: true, Caps: []string{"manage"}}
		r.admins.Allow("zed-token", other)
		r.admins.Seat("t2", core.Member{Username: core.BridgeUsername("globex"), Kind: "service"})
		r.enroll.Rearm("https://d.example/enroll#en_zed")
		_, err := r.connect.Reconnect(ctx, other, core.ReconnectRequest{EnrollURL: "https://d.example/enroll#en_zed", Bearer: "zed-token"})
		if !errors.Is(err, core.ErrNotConnected) {
			t.Fatalf("Reconnect of an organization that never connected = %v, want ErrNotConnected", err)
		}
		if _, err := r.orgs.Get(ctx, "t2"); !errors.Is(err, core.ErrNotFound) {
			t.Fatal("a record was made for the other organization")
		}
		if len(r.enroll.Keys) != 1 {
			t.Fatal("a refused reconnect spent the enrollment URL")
		}
		unchanged(t, r, before)
	})
	t.Run("never connected", func(t *testing.T) {
		g := newGateway(t)
		_, err := g.connect.Reconnect(ctx, g.who, core.ReconnectRequest{EnrollURL: g.enroll.URL, Bearer: "admin-token"})
		if !errors.Is(err, core.ErrNotConnected) {
			t.Fatalf("Reconnect = %v, want ErrNotConnected", err)
		}
	})
	t.Run("the stored tokens are revoked", func(t *testing.T) {
		r := newReconnecting(t)
		before, _ := r.orgs.Get(ctx, "t1")
		r.check.Bot = "xoxb-new" // Slack no longer accepts the stored bot token
		if _, err := r.connect.Reconnect(ctx, r.eve, r.eveReq()); !errors.Is(err, core.ErrTokenInvalid) {
			t.Fatalf("Reconnect = %v, want ErrTokenInvalid: connect again", err)
		}
		if len(r.enroll.Keys) != 1 {
			t.Fatal("an enrollment URL was spent before the tokens were checked")
		}
		unchanged(t, r, before)
	})
	t.Run("another workspace's tokens", func(t *testing.T) {
		r := newReconnecting(t)
		before, _ := r.orgs.Get(ctx, "t1")
		r.check.Team = core.TeamInfo{TeamID: "T9", TeamName: "Other", BotUserID: "U9"}
		if _, err := r.connect.Reconnect(ctx, r.eve, r.eveReq()); !errors.Is(err, core.ErrTokenInvalid) {
			t.Fatalf("Reconnect = %v, want ErrTokenInvalid", err)
		}
		unchanged(t, r, before)
	})
	t.Run("bad input", func(t *testing.T) {
		r := newReconnecting(t)
		for _, req := range []core.ReconnectRequest{
			{EnrollURL: " ", Bearer: "eve-token"},
			{EnrollURL: "https://d.example/enroll#en_eve", Username: "someone-else", Bearer: "eve-token"},
		} {
			if _, err := r.connect.Reconnect(ctx, r.eve, req); !errors.Is(err, core.ErrBadInput) {
				t.Errorf("Reconnect(%+v) = %v, want ErrBadInput", req, err)
			}
		}
	})
	t.Run("no member for the plugin", func(t *testing.T) {
		g := newGateway(t)
		_, _ = g.connect.Connect(ctx, g.who, g.req())
		g2 := core.NewFakeAdmins()
		g2.Allow("admin-token", g.who)
		c := core.NewConnect(g.orgs, g.sealer, g.check, g2, g.enroll, core.NewFakeBridgeKey, g.clock)
		g.enroll.Rearm("https://d.example/enroll#en_2")
		if _, err := c.Reconnect(ctx, g.who, core.ReconnectRequest{EnrollURL: "https://d.example/enroll#en_2", Bearer: "admin-token"}); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Reconnect = %v, want ErrBridgeMember", err)
		}
	})
	t.Run("an enrollment for another identity", func(t *testing.T) {
		r := newReconnecting(t)
		before, _ := r.orgs.Get(ctx, "t1")
		r.enroll.Username = "eve"
		if _, err := r.connect.Reconnect(ctx, r.eve, r.eveReq()); !errors.Is(err, core.ErrBridgeMember) {
			t.Fatalf("Reconnect = %v, want ErrBridgeMember", err)
		}
		unchanged(t, r, before)
	})
	t.Run("a bad enrollment", func(t *testing.T) {
		r := newReconnecting(t)
		before, _ := r.orgs.Get(ctx, "t1")
		req := r.eveReq()
		req.EnrollURL = "https://d.example/enroll#en_spent"
		if _, err := r.connect.Reconnect(ctx, r.eve, req); !errors.Is(err, core.ErrEnrollFailed) {
			t.Fatalf("Reconnect = %v, want ErrEnrollFailed", err)
		}
		unchanged(t, r, before)
	})
	t.Run("store and port failures", func(t *testing.T) {
		r := newReconnecting(t)
		r.admins.MembersErr = errors.New("directory down")
		if _, err := r.connect.Reconnect(ctx, r.eve, r.eveReq()); err == nil {
			t.Fatal("Reconnect worked with the members unreadable")
		}
		r.admins.MembersErr = nil
		r.orgs.Err = errors.New("db down")
		if _, err := r.connect.Reconnect(ctx, r.eve, r.eveReq()); err == nil {
			t.Fatal("Reconnect worked with the store down")
		}
	})
}

// The names that Connect takes, a self-service organization's included.
func TestReconnectTakesTheDirectorysName(t *testing.T) {
	r := newReconnecting(t)
	ctx := context.Background()
	name := "acme." + core.BridgeUsername("acme")
	r.admins.Seat("t1", core.Member{Username: name, Kind: "service"})
	r.enroll.Username = name
	req := r.eveReq()
	req.Username = name
	if _, err := r.connect.Reconnect(ctx, r.eve, req); err != nil {
		t.Fatal(err)
	}
	if id := r.identity(t); id != fmt.Sprintf(`{"username":%q,"key":2}`, name) {
		t.Fatalf("identity = %s", id)
	}
}

func TestReconnectOnAPausedOrganizationStillListsChannels(t *testing.T) {
	r := newReconnecting(t)
	ctx := context.Background()
	o, _ := r.orgs.Get(ctx, "t1")
	_ = r.orgs.SetStateIf(ctx, "t1", o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, core.OrgPaused, core.ReasonSponsorInactive)
	st, err := r.links.Status(ctx, "t1")
	if err != nil || !st.Connected || st.Org.State != core.OrgPaused || st.Org.Reason != core.ReasonSponsorInactive {
		t.Fatalf("Status = %+v, %v; a paused organization is still joined to Slack", st, err)
	}
	if _, err := r.links.Channels(ctx, "t1"); err != nil {
		t.Fatalf("Channels of a paused organization = %v", err)
	}
}
