package coretest

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// orgOf makes an organization record for a tenant and a team.
func orgOf(tenant, team string) core.Org {
	return core.Org{
		Tenant: tenant, TenantSlug: tenant + "-slug", TeamID: team, TeamName: team + " workspace", BotUserID: "U0BOT",
		SealedBotToken: []byte("sealed-bot-" + tenant), SealedAppToken: []byte("sealed-app-" + tenant), SealedIdentity: []byte("sealed-id-" + tenant),
		State: core.OrgConnected, CreatedBy: "dana",
	}
}

func linkOf(tenant, conversation, channel string) core.LinkRecord {
	return core.LinkRecord{
		Tenant: tenant, Conversation: conversation, ConversationID: "id-" + conversation, Channel: channel,
		ChannelName: "name-" + channel, Kinds: []string{"post.report"}, CreatedBy: "dana",
	}
}

// OrgsEnv is an Orgs.
type OrgsEnv struct{ O core.Orgs }

// Orgs runs the contract of core.Orgs.
func Orgs(t *testing.T, newEnv func(t *testing.T) OrgsEnv) {
	t.Run("an organization with no app-level token", func(t *testing.T) {
		e := newEnv(t)
		o := orgOf("t9", "T9")
		o.SealedAppToken = nil
		if err := e.O.Put(ctx(t), o); err != nil {
			t.Fatal(err)
		}
		got, err := e.O.Get(ctx(t), "t9")
		if err != nil || len(got.SealedAppToken) != 0 || !got.HTTPEvents() {
			t.Fatalf("Get = %+v, %v; want an organization that takes HTTPS events", got, err)
		}
		if err := e.O.SetStateIf(ctx(t), "t9", o.SealedBotToken, nil, o.SealedIdentity, core.OrgDisconnected, "gone"); err != nil {
			t.Fatalf("SetStateIf with no app token: %v", err)
		}
		if got, _ := e.O.Get(ctx(t), "t9"); got.State != core.OrgDisconnected {
			t.Fatalf("the state is %q after SetStateIf", got.State)
		}
		// a record that holds an app token is not the one that holds none
		if err := e.O.SetStateIf(ctx(t), "t9", o.SealedBotToken, []byte("x"), o.SealedIdentity, core.OrgConnected, ""); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("SetStateIf with another app token = %v, want ErrNotFound", err)
		}
	})

	t.Run("put, get and by team", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.O.Get(ctx(t), "t1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Get of an unknown tenant = %v, want ErrNotFound", err)
		}
		if _, err := e.O.ByTeam(ctx(t), "T1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("ByTeam of an unknown team = %v, want ErrNotFound", err)
		}
		if err := e.O.Put(ctx(t), orgOf("t1", "T1")); err != nil {
			t.Fatal(err)
		}
		got, err := e.O.Get(ctx(t), "t1")
		if err != nil {
			t.Fatal(err)
		}
		want := orgOf("t1", "T1")
		if got.TenantSlug != want.TenantSlug || got.TeamID != "T1" || got.TeamName != want.TeamName || got.BotUserID != "U0BOT" ||
			!bytes.Equal(got.SealedBotToken, want.SealedBotToken) || !bytes.Equal(got.SealedAppToken, want.SealedAppToken) ||
			!bytes.Equal(got.SealedIdentity, want.SealedIdentity) || got.State != core.OrgConnected || got.CreatedBy != "dana" {
			t.Fatalf("Get = %+v, want %+v", got, want)
		}
		if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
			t.Fatalf("the store did not set the times: %+v", got)
		}
		byTeam, err := e.O.ByTeam(ctx(t), "T1")
		if err != nil || byTeam.Tenant != "t1" {
			t.Fatalf("ByTeam = %+v, %v", byTeam, err)
		}
	})

	t.Run("a second put replaces the record and keeps its links and created time", func(t *testing.T) {
		e := newEnv(t)
		_ = e.O.Put(ctx(t), orgOf("t1", "T1"))
		first, _ := e.O.Get(ctx(t), "t1")
		if err := e.O.PutLink(ctx(t), linkOf("t1", "talk", "C1")); err != nil {
			t.Fatal(err)
		}
		again := orgOf("t1", "T2")
		again.SealedBotToken = []byte("new-bot")
		if err := e.O.Put(ctx(t), again); err != nil {
			t.Fatal(err)
		}
		got, _ := e.O.Get(ctx(t), "t1")
		if got.TeamID != "T2" || string(got.SealedBotToken) != "new-bot" {
			t.Fatalf("the record was not replaced: %+v", got)
		}
		if !got.CreatedAt.Equal(first.CreatedAt) {
			t.Fatalf("CreatedAt changed: %v -> %v", first.CreatedAt, got.CreatedAt)
		}
		if links, _ := e.O.Links(ctx(t), "t1"); len(links) != 1 {
			t.Fatalf("a replaced record lost its links: %+v", links)
		}
		if _, err := e.O.ByTeam(ctx(t), "T1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("the old workspace still points at the tenant: %v", err)
		}
	})

	t.Run("one workspace, one organization", func(t *testing.T) {
		e := newEnv(t)
		if err := e.O.Put(ctx(t), orgOf("t1", "T1")); err != nil {
			t.Fatal(err)
		}
		if err := e.O.Put(ctx(t), orgOf("t2", "T1")); !errors.Is(err, core.ErrTeamTaken) {
			t.Fatalf("Put of a taken workspace = %v, want ErrTeamTaken", err)
		}
		if _, err := e.O.Get(ctx(t), "t2"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("the refused record is there: %v", err)
		}
		if err := e.O.Put(ctx(t), orgOf("t2", "T2")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("state", func(t *testing.T) {
		e := newEnv(t)
		o := orgOf("t1", "T1")
		if err := e.O.SetStateIf(ctx(t), "nobody", o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, core.OrgDisconnected, "x"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("SetStateIf of an unknown tenant = %v, want ErrNotFound", err)
		}
		_ = e.O.Put(ctx(t), o)
		before, _ := e.O.Get(ctx(t), "t1")
		if err := e.O.SetStateIf(ctx(t), "t1", o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, core.OrgDisconnected, "the app was removed"); err != nil {
			t.Fatal(err)
		}
		got, _ := e.O.Get(ctx(t), "t1")
		if got.State != core.OrgDisconnected || got.Reason != "the app was removed" || !bytes.Equal(got.SealedBotToken, before.SealedBotToken) {
			t.Fatalf("SetStateIf: %+v", got)
		}
	})

	t.Run("a paused record, and back", func(t *testing.T) {
		e := newEnv(t)
		o := orgOf("t1", "T1")
		_ = e.O.Put(ctx(t), o)
		_ = e.O.PutLink(ctx(t), linkOf("t1", "talk", "C1"))
		if err := e.O.SetStateIf(ctx(t), "t1", o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, core.OrgPaused, core.ReasonSponsorInactive); err != nil {
			t.Fatal(err)
		}
		got, _ := e.O.Get(ctx(t), "t1")
		if got.State != core.OrgPaused || got.Reason != core.ReasonSponsorInactive || !bytes.Equal(got.SealedIdentity, o.SealedIdentity) || got.CreatedBy != "dana" {
			t.Fatalf("a paused record: %+v", got)
		}
		all, _ := e.O.All(ctx(t))
		if len(all) != 1 || all[0].State != core.OrgPaused {
			t.Fatalf("All = %+v: a paused record is still listed, for the worker to ask again", all)
		}
		if err := e.O.SetStateIf(ctx(t), "t1", o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, core.OrgConnected, ""); err != nil {
			t.Fatal(err)
		}
		got, _ = e.O.Get(ctx(t), "t1")
		if got.State != core.OrgConnected || got.Reason != "" {
			t.Fatalf("back to connected: %+v", got)
		}
		if links, _ := e.O.Links(ctx(t), "t1"); len(links) != 1 {
			t.Fatalf("links = %+v", links)
		}
	})

	t.Run("state only while the record holds the same identity", func(t *testing.T) {
		e := newEnv(t)
		old := orgOf("t1", "T1")
		_ = e.O.Put(ctx(t), old)
		// An admin reconnected: the tokens are the same, the identity is new.
		cur := old
		cur.SealedIdentity = []byte("sealed-id-new")
		_ = e.O.Put(ctx(t), cur)
		if err := e.O.SetStateIf(ctx(t), "t1", old.SealedBotToken, old.SealedAppToken, old.SealedIdentity, core.OrgPaused, core.ReasonSponsorInactive); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("SetStateIf with the old identity = %v, want ErrNotFound", err)
		}
		if got, _ := e.O.Get(ctx(t), "t1"); got.State != core.OrgConnected {
			t.Fatalf("the reconnected record was changed: %+v", got)
		}
		if err := e.O.SetStateIf(ctx(t), "t1", cur.SealedBotToken, cur.SealedAppToken, cur.SealedIdentity, core.OrgPaused, core.ReasonSponsorInactive); err != nil {
			t.Fatalf("SetStateIf with the current secrets = %v", err)
		}
	})

	t.Run("state only while the record holds the same tokens", func(t *testing.T) {
		e := newEnv(t)
		old := orgOf("t1", "T1")
		_ = e.O.Put(ctx(t), old)
		// The admin connected again: new tokens.
		cur := old
		cur.SealedBotToken = []byte("sealed-bot-new")
		_ = e.O.Put(ctx(t), cur)
		if err := e.O.SetStateIf(ctx(t), "t1", old.SealedBotToken, old.SealedAppToken, old.SealedIdentity, core.OrgDisconnected, "x"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("SetStateIf with the old bot token = %v, want ErrNotFound", err)
		}
		other := cur
		other.SealedAppToken = []byte("sealed-app-other")
		if err := e.O.SetStateIf(ctx(t), "t1", other.SealedBotToken, other.SealedAppToken, other.SealedIdentity, core.OrgDisconnected, "x"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("SetStateIf with another app token = %v, want ErrNotFound", err)
		}
		if got, _ := e.O.Get(ctx(t), "t1"); got.State != core.OrgConnected {
			t.Fatalf("the new connection was changed: %+v", got.State)
		}
	})

	t.Run("a revocation racing a new connection never disconnects it", func(t *testing.T) {
		e := newEnv(t)
		for i := range 30 {
			old := orgOf("t1", "T1")
			_ = e.O.Put(ctx(t), old)
			cur := old
			cur.SealedBotToken = []byte(fmt.Sprintf("sealed-bot-new-%d", i))
			var wg sync.WaitGroup
			wg.Go(func() { _ = e.O.Put(ctx(t), cur) })
			wg.Go(func() {
				_ = e.O.SetStateIf(ctx(t), "t1", old.SealedBotToken, old.SealedAppToken, old.SealedIdentity, core.OrgDisconnected, "revoked")
			})
			wg.Wait()
			got, _ := e.O.Get(ctx(t), "t1")
			if !bytes.Equal(got.SealedBotToken, cur.SealedBotToken) || got.State != core.OrgConnected {
				t.Fatalf("round %d: the new connection is %q with bot %q", i, got.State, got.SealedBotToken)
			}
		}
	})

	t.Run("links", func(t *testing.T) {
		e := newEnv(t)
		if err := e.O.PutLink(ctx(t), linkOf("t1", "talk", "C1")); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("PutLink without an organization = %v, want ErrNotFound", err)
		}
		_ = e.O.Put(ctx(t), orgOf("t1", "T1"))
		_ = e.O.Put(ctx(t), orgOf("t2", "T2"))
		for _, l := range []core.LinkRecord{linkOf("t1", "zeta", "C2"), linkOf("t1", "alpha", "C1"), linkOf("t2", "alpha", "C1")} {
			if err := e.O.PutLink(ctx(t), l); err != nil {
				t.Fatal(err)
			}
		}
		got, err := e.O.Links(ctx(t), "t1")
		if err != nil || len(got) != 2 || got[0].Conversation != "alpha" || got[1].Conversation != "zeta" {
			t.Fatalf("Links(t1) = %+v, %v; want alpha, zeta in order", got, err)
		}
		a := got[0]
		if a.Channel != "C1" || a.ChannelName != "name-C1" || a.ConversationID != "id-alpha" || !slices.Equal(a.Kinds, []string{"post.report"}) ||
			a.CreatedBy != "dana" || a.State != core.LinkPending || a.CreatedAt.IsZero() {
			t.Fatalf("link round trip: %+v", a)
		}
		if other, _ := e.O.Links(ctx(t), "t2"); len(other) != 1 {
			t.Fatalf("a channel id is free in another organization: %+v", other)
		}
		if none, err := e.O.Links(ctx(t), "nobody"); err != nil || len(none) != 0 {
			t.Fatalf("Links of an unknown tenant = %+v, %v", none, err)
		}

		// A channel is in one link of an organization.
		if err := e.O.PutLink(ctx(t), linkOf("t1", "other", "C1")); !errors.Is(err, core.ErrChannelTaken) {
			t.Fatalf("PutLink with a used channel = %v, want ErrChannelTaken", err)
		}
		// The same conversation again replaces its link.
		moved := linkOf("t1", "alpha", "C3")
		if err := e.O.PutLink(ctx(t), moved); err != nil {
			t.Fatal(err)
		}
		got, _ = e.O.Links(ctx(t), "t1")
		if len(got) != 2 || got[0].Channel != "C3" || !got[0].CreatedAt.Equal(a.CreatedAt) {
			t.Fatalf("a link put again: %+v", got)
		}
	})

	t.Run("link state", func(t *testing.T) {
		e := newEnv(t)
		_ = e.O.Put(ctx(t), orgOf("t1", "T1"))
		if err := e.O.SetLinkState(ctx(t), "t1", "talk", core.LinkRunning, ""); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("SetLinkState of an unknown link = %v, want ErrNotFound", err)
		}
		_ = e.O.PutLink(ctx(t), linkOf("t1", "talk", "C1"))
		if err := e.O.SetLinkState(ctx(t), "t1", "talk", core.LinkRefused, "not_member"); err != nil {
			t.Fatal(err)
		}
		got, _ := e.O.Links(ctx(t), "t1")
		if got[0].State != core.LinkRefused || got[0].Reason != "not_member" {
			t.Fatalf("link state: %+v", got[0])
		}
	})

	t.Run("delete a link, and delete an organization for good", func(t *testing.T) {
		e := newEnv(t)
		_ = e.O.Put(ctx(t), orgOf("t1", "T1"))
		_ = e.O.Put(ctx(t), orgOf("t2", "T2"))
		_ = e.O.PutLink(ctx(t), linkOf("t1", "a", "C1"))
		_ = e.O.PutLink(ctx(t), linkOf("t1", "b", "C2"))
		_ = e.O.PutLink(ctx(t), linkOf("t2", "a", "C1"))
		if err := e.O.DeleteLink(ctx(t), "t1", "a"); err != nil {
			t.Fatal(err)
		}
		if err := e.O.DeleteLink(ctx(t), "t1", "never"); err != nil {
			t.Fatalf("DeleteLink of an unknown link = %v, want nil", err)
		}
		if links, _ := e.O.Links(ctx(t), "t1"); len(links) != 1 || links[0].Conversation != "b" {
			t.Fatalf("after DeleteLink: %+v", links)
		}
		if err := e.O.Delete(ctx(t), "t1"); err != nil {
			t.Fatal(err)
		}
		if err := e.O.Delete(ctx(t), "t1"); err != nil {
			t.Fatalf("Delete of an unknown tenant = %v, want nil", err)
		}
		if _, err := e.O.Get(ctx(t), "t1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Get after Delete = %v", err)
		}
		if links, _ := e.O.Links(ctx(t), "t1"); len(links) != 0 {
			t.Fatalf("Delete left links: %+v", links)
		}
		if _, err := e.O.ByTeam(ctx(t), "T1"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Delete left the workspace: %v", err)
		}
		if links, _ := e.O.Links(ctx(t), "t2"); len(links) != 1 {
			t.Fatalf("Delete of t1 touched t2: %+v", links)
		}
		// The workspace is free again.
		if err := e.O.Put(ctx(t), orgOf("t3", "T1")); err != nil {
			t.Fatalf("Put of a freed workspace: %v", err)
		}
	})

	t.Run("all", func(t *testing.T) {
		e := newEnv(t)
		if all, err := e.O.All(ctx(t)); err != nil || len(all) != 0 {
			t.Fatalf("All of an empty store = %+v, %v", all, err)
		}
		_ = e.O.Put(ctx(t), orgOf("b", "T2"))
		_ = e.O.Put(ctx(t), orgOf("a", "T1"))
		all, err := e.O.All(ctx(t))
		if err != nil || len(all) != 2 || all[0].Tenant != "a" || all[1].Tenant != "b" {
			t.Fatalf("All = %+v, %v; want a, b", all, err)
		}
	})

	t.Run("watch tells which tenant changed", func(t *testing.T) {
		e := newEnv(t)
		wctx, cancel := contextWithCancel(t)
		ch, err := e.O.Watch(wctx)
		if err != nil {
			t.Fatal(err)
		}
		// expect waits for an event for tenant; other events are skipped
		// (they may repeat), but the tenant must come.
		expect := func(tenant string) {
			t.Helper()
			deadline := time.After(10 * time.Second)
			for {
				select {
				case got, ok := <-ch:
					if !ok {
						t.Fatalf("the watch closed while waiting for %s", tenant)
					}
					if got == tenant {
						return
					}
				case <-deadline:
					t.Fatalf("no event for %s", tenant)
				}
			}
		}
		_ = e.O.Put(ctx(t), orgOf("t1", "T1"))
		expect("t1")
		_ = e.O.PutLink(ctx(t), linkOf("t1", "talk", "C1"))
		expect("t1")
		o := orgOf("t1", "T1")
		_ = e.O.SetStateIf(ctx(t), "t1", o.SealedBotToken, o.SealedAppToken, o.SealedIdentity, core.OrgDisconnected, "x")
		expect("t1")
		_ = e.O.Put(ctx(t), orgOf("t2", "T2"))
		expect("t2")
		_ = e.O.Delete(ctx(t), "t2")
		expect("t2")
		cancel()
		closed := time.After(10 * time.Second)
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					return
				}
			case <-closed:
				t.Fatal("the watch did not close when its context ended")
			}
		}
	})
}

// SealerEnv is a Sealer, one with another key, and a way to make a sealer
// that holds a new key and the old one.
type SealerEnv struct {
	S core.Sealer
	// Other holds a key that S does not.
	Other core.Sealer
	// Rotated answers a sealer that seals with a new key and still opens
	// what S sealed.
	Rotated func() core.Sealer
}

// Sealer runs the contract of core.Sealer.
func Sealer(t *testing.T, newEnv func(t *testing.T) SealerEnv) {
	const tenant, field = "t1", core.FieldBotToken
	t.Run("seal and open", func(t *testing.T) {
		e := newEnv(t)
		for _, plain := range [][]byte{[]byte("xoxb-secret-token"), {}, bytes.Repeat([]byte{0, 255, 7}, 5000)} {
			sealed, err := e.S.Seal(tenant, field, plain)
			if err != nil {
				t.Fatal(err)
			}
			if len(plain) > 8 && bytes.Contains(sealed, plain[:8]) {
				t.Fatal("the sealed value holds the plain text")
			}
			got, err := e.S.Open(tenant, field, sealed)
			if err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("Open(Seal(x)) = %q, %v", got, err)
			}
		}
	})
	t.Run("a changed or foreign value is refused", func(t *testing.T) {
		e := newEnv(t)
		sealed, _ := e.S.Seal(tenant, field, []byte("xoxb-secret-token"))
		for i := range sealed {
			bad := bytes.Clone(sealed)
			bad[i] ^= 1
			if got, err := e.S.Open(tenant, field, bad); err == nil && !bytes.Equal(got, []byte("xoxb-secret-token")) {
				t.Fatalf("a changed byte %d opened as %q", i, got)
			}
		}
		for _, junk := range [][]byte{nil, {}, []byte("junk"), sealed[:len(sealed)/2]} {
			if _, err := e.S.Open(tenant, field, junk); err == nil {
				t.Fatalf("Open(%q) worked", junk)
			}
		}
		if _, err := e.Other.Open(tenant, field, sealed); err == nil {
			t.Fatal("a sealer with another key opened the value")
		}
	})
	t.Run("a value opens only for its tenant and field", func(t *testing.T) {
		e := newEnv(t)
		sealed, err := e.S.Seal(tenant, field, []byte("xoxb-secret-token"))
		if err != nil {
			t.Fatal(err)
		}
		for _, other := range [][2]string{{"t2", field}, {tenant, core.FieldAppToken}, {tenant, core.FieldIdentity}, {"", field}, {tenant + field, ""}, {"t", "1" + field}} {
			if got, err := e.S.Open(other[0], other[1], sealed); err == nil {
				t.Fatalf("a value of %s/%s opened as %s/%s: %q", tenant, field, other[0], other[1], got)
			}
		}
	})
	t.Run("a key ring opens an old key's values", func(t *testing.T) {
		e := newEnv(t)
		old, _ := e.S.Seal(tenant, field, []byte("old secret"))
		r := e.Rotated()
		got, err := r.Open(tenant, field, old)
		if err != nil || string(got) != "old secret" {
			t.Fatalf("the rotated sealer did not open an old value: %q, %v", got, err)
		}
		fresh, _ := r.Seal(tenant, field, []byte("new secret"))
		if _, err := e.S.Open(tenant, field, fresh); err == nil {
			t.Fatal("the old key opened a value of the new key")
		}
		if got, err := r.Open(tenant, field, fresh); err != nil || string(got) != "new secret" {
			t.Fatalf("the rotated sealer's own value: %q, %v", got, err)
		}
	})
}

// AdminsEnv is an Admins and the tokens to try.
type AdminsEnv struct {
	A core.Admins
	// Admin is the token of an admin seat with manage; Want is who it is.
	Admin string
	Want  core.Principal
	// Member is a valid token that is not an admin.
	Member string
	// NoManage is a valid admin token without the manage capability.
	NoManage string
	// Members are the members of the admin's tenant, in any order.
	Members []core.Member
}

// Admins runs the contract of core.Admins.
func Admins(t *testing.T, newEnv func(t *testing.T) AdminsEnv) {
	t.Run("an admin with manage", func(t *testing.T) {
		e := newEnv(t)
		got, err := e.A.Verify(ctx(t), e.Admin)
		if err != nil {
			t.Fatal(err)
		}
		if got.Tenant != e.Want.Tenant || got.TenantSlug != e.Want.TenantSlug || got.Username != e.Want.Username || !got.IsAdmin || !slices.Contains(got.Caps, "manage") {
			t.Fatalf("Verify = %+v, want %+v", got, e.Want)
		}
	})
	t.Run("a member is not an admin", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.A.Verify(ctx(t), e.Member); !errors.Is(err, core.ErrNotAdmin) {
			t.Fatalf("Verify(member) = %v, want ErrNotAdmin", err)
		}
	})
	t.Run("an admin without manage is refused", func(t *testing.T) {
		e := newEnv(t)
		if e.NoManage == "" {
			t.Skip("no such token in this environment")
		}
		if _, err := e.A.Verify(ctx(t), e.NoManage); !errors.Is(err, core.ErrNotAdmin) {
			t.Fatalf("Verify(no manage) = %v, want ErrNotAdmin", err)
		}
	})
	t.Run("a token that is not valid is unauthorized", func(t *testing.T) {
		e := newEnv(t)
		for _, bad := range []string{"", "junk", "a.b.c", e.Admin + "x"} {
			if _, err := e.A.Verify(ctx(t), bad); !errors.Is(err, core.ErrUnauthorized) {
				t.Fatalf("Verify(%q) = %v, want ErrUnauthorized", bad, err)
			}
			if _, err := e.A.Members(ctx(t), bad); !errors.Is(err, core.ErrUnauthorized) {
				t.Fatalf("Members(%q) = %v, want ErrUnauthorized", bad, err)
			}
		}
	})
	t.Run("an admin lists the members of its tenant", func(t *testing.T) {
		e := newEnv(t)
		got, err := e.A.Members(ctx(t), e.Admin)
		if err != nil {
			t.Fatal(err)
		}
		key := func(m core.Member) string { return fmt.Sprintf("%s/%s/%v", m.Username, m.Kind, m.IsAdmin) }
		want := make([]string, 0, len(e.Members))
		for _, m := range e.Members {
			want = append(want, key(m))
		}
		have := make([]string, 0, len(got))
		for _, m := range got {
			have = append(have, key(m))
		}
		slices.Sort(want)
		slices.Sort(have)
		if !slices.Equal(have, want) {
			t.Fatalf("Members = %v, want %v", have, want)
		}
		if _, err := e.A.Members(ctx(t), e.Member); !errors.Is(err, core.ErrNotAdmin) {
			t.Fatalf("Members(member) = %v, want ErrNotAdmin", err)
		}
	})
}

// SlackCheckEnv is a SlackCheck on a workspace, with the tokens it takes
// and the drivers that change the workspace.
type SlackCheckEnv struct {
	C        core.SlackCheck
	Bot, App string
	Team     core.TeamInfo
	// In are the channels that the bot is in, a private one too. The
	// workspace also has Out, a public channel that the bot is not in,
	// Hidden, a private one that it is not in, and an archived one that it
	// is in.
	In          []core.Channel
	Out, Hidden string
	// SocketOff turns Socket Mode off for the app.
	SocketOff func()
}

// SlackCheck runs the contract of core.SlackCheck.
func SlackCheck(t *testing.T, newEnv func(t *testing.T) SlackCheckEnv) {
	t.Run("check answers the workspace and the bot", func(t *testing.T) {
		e := newEnv(t)
		got, err := e.C.Check(ctx(t), e.Bot, e.App)
		if err != nil || got != e.Team {
			t.Fatalf("Check = %+v, %v; want %+v", got, err, e.Team)
		}
	})
	t.Run("check bot answers the workspace of a bot token alone", func(t *testing.T) {
		e := newEnv(t)
		got, err := e.C.CheckBot(ctx(t), e.Bot)
		if err != nil || got != e.Team {
			t.Fatalf("CheckBot = %+v, %v; want %+v", got, err, e.Team)
		}
		if _, err := e.C.CheckBot(ctx(t), "nope-bot-secret"); !errors.Is(err, core.ErrTokenInvalid) || bytes.Contains([]byte(err.Error()), []byte("nope-bot-secret")) {
			t.Fatalf("CheckBot(bad bot) = %v, want ErrTokenInvalid with no token in it", err)
		}
	})
	t.Run("a token that Slack refuses", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.C.Check(ctx(t), "nope", e.App); !errors.Is(err, core.ErrTokenInvalid) {
			t.Fatalf("Check(bad bot) = %v, want ErrTokenInvalid", err)
		}
		if _, err := e.C.Check(ctx(t), e.Bot, "nope"); !errors.Is(err, core.ErrTokenInvalid) {
			t.Fatalf("Check(bad app) = %v, want ErrTokenInvalid", err)
		}
	})
	t.Run("an error never holds a token", func(t *testing.T) {
		e := newEnv(t)
		for _, pair := range [][2]string{{"nope-bot-secret", e.App}, {e.Bot, "nope-app-secret"}} {
			_, err := e.C.Check(ctx(t), pair[0], pair[1])
			if err == nil {
				t.Fatal("Check accepted a bad token")
			}
			for _, secret := range []string{"nope-bot-secret", "nope-app-secret"} {
				if bytes.Contains([]byte(err.Error()), []byte(secret)) {
					t.Fatalf("the error holds a token: %v", err)
				}
			}
		}
	})
	t.Run("Socket Mode off", func(t *testing.T) {
		e := newEnv(t)
		e.SocketOff()
		if _, err := e.C.Check(ctx(t), e.Bot, e.App); !errors.Is(err, core.ErrSocketModeOff) {
			t.Fatalf("Check with Socket Mode off = %v, want ErrSocketModeOff", err)
		}
	})
	t.Run("the channels of the bot", func(t *testing.T) {
		e := newEnv(t)
		got, err := e.C.BotChannels(ctx(t), e.Bot)
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(got, func(a, b core.Channel) int { return compareStrings(a.ID, b.ID) })
		want := slices.Clone(e.In)
		slices.SortFunc(want, func(a, b core.Channel) int { return compareStrings(a.ID, b.ID) })
		if len(got) != len(want) {
			t.Fatalf("BotChannels = %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i].ID != want[i].ID || got[i].Name != want[i].Name || !got[i].Member || got[i].Private != want[i].Private || got[i].Archived {
				t.Fatalf("channel %d = %+v, want %+v", i, got[i], want[i])
			}
		}
		if _, err := e.C.BotChannels(ctx(t), "nope"); !errors.Is(err, core.ErrTokenInvalid) {
			t.Fatalf("BotChannels(bad bot) = %v, want ErrTokenInvalid", err)
		}
	})
	t.Run("one channel", func(t *testing.T) {
		e := newEnv(t)
		for _, want := range e.In {
			if got, err := e.C.Channel(ctx(t), e.Bot, want.ID); err != nil || got != want {
				t.Fatalf("Channel = %+v, %v; want %+v", got, err, want)
			}
		}
		if got, err := e.C.Channel(ctx(t), e.Bot, e.Out); err != nil || got.ID != e.Out || got.Member {
			t.Fatalf("a public channel that the bot is not in = %+v, %v", got, err)
		}
		for _, id := range []string{e.Hidden, "CNOSUCH"} {
			if _, err := e.C.Channel(ctx(t), e.Bot, id); !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("Channel(%s) = %v, want ErrNotFound", id, err)
			}
		}
		if _, err := e.C.Channel(ctx(t), "nope", e.Out); !errors.Is(err, core.ErrTokenInvalid) {
			t.Fatalf("Channel(bad bot) = %v, want ErrTokenInvalid", err)
		}
	})
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// BridgeKeyEnv makes new keys.
type BridgeKeyEnv struct {
	New func() (core.BridgeKey, error)
}

// BridgeKey runs the contract of core.BridgeKey: a 32-byte public key, and
// an identity file that names the username it is written for.
func BridgeKey(t *testing.T, newEnv func(t *testing.T) BridgeKeyEnv) {
	t.Run("a key and its identity file", func(t *testing.T) {
		e := newEnv(t)
		k, err := e.New()
		if err != nil {
			t.Fatal(err)
		}
		if len(k.PublicKey()) != 32 {
			t.Fatalf("the public key is %d bytes, want 32", len(k.PublicKey()))
		}
		for _, name := range []string{"slack-gateway-acme", "acme.slack-gateway-acme"} {
			id, err := k.Identity(name)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(id, []byte(`"username"`)) || !bytes.Contains(id, []byte(`"`+name+`"`)) {
				t.Fatalf("the identity file for %s is %s", name, id)
			}
		}
		if _, err := k.Identity(""); err == nil {
			t.Fatal("an identity file with no username")
		}
	})
}

// KeyRevokerEnv is a KeyRevoker, a token that may revoke and one that may
// not, and two identity files whose keys the directory holds.
type KeyRevokerEnv struct {
	R           core.KeyRevoker
	Bearer, Bad string
	// Identity and Other are identity files with keys that the directory
	// holds. Held tells if it still holds the key of an identity file.
	Identity, Other []byte
	Held            func(identity []byte) bool
}

// KeyRevoker runs the contract of core.KeyRevoker: the old key is revoked
// and no other key is; revoking a key that is gone is not an error; a
// token that may not revoke cannot.
func KeyRevoker(t *testing.T, newEnv func(t *testing.T) KeyRevokerEnv) {
	t.Run("revokes the key it is given and no other", func(t *testing.T) {
		e := newEnv(t)
		if err := e.R.Revoke(ctx(t), e.Bearer, e.Identity); err != nil {
			t.Fatal(err)
		}
		if e.Held(e.Identity) || !e.Held(e.Other) {
			t.Fatalf("held after: identity %v, other %v; want the first gone and the second kept", e.Held(e.Identity), e.Held(e.Other))
		}
	})
	t.Run("a key that is gone is not an error", func(t *testing.T) {
		e := newEnv(t)
		for range 2 {
			if err := e.R.Revoke(ctx(t), e.Bearer, e.Identity); err != nil {
				t.Fatalf("Revoke = %v", err)
			}
		}
	})
	t.Run("a token that may not revoke cannot", func(t *testing.T) {
		e := newEnv(t)
		if err := e.R.Revoke(ctx(t), e.Bad, e.Identity); err == nil || !e.Held(e.Identity) {
			t.Fatalf("Revoke with a bad token = %v, key held %v", err, e.Held(e.Identity))
		}
	})
}
