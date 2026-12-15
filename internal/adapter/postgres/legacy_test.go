package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// oldPutLink is PutLink of v0.3.0, word for word: it knows only link_talk
// and link_approve. A rolling update, or a roll back, can run it against the
// schema of this version. The database must still end the permissions of a
// link that gets another channel or conversation id.
func oldPutLink(ctx context.Context, pool *pgxpool.Pool, l core.LinkRecord) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, table := range []string{"link_talk", "link_approve"} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+table+` t USING links l
				WHERE l.tenant = t.tenant AND l.conversation = t.conversation AND l.tenant = $1 AND l.conversation = $2
				AND (l.conversation_id <> $3 OR l.channel <> $4)`, l.Tenant, l.Conversation, l.ConversationID, l.Channel); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
INSERT INTO links (tenant, conversation, conversation_id, channel, channel_name, kinds, state, reason, created_by, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, COALESCE($10, now()))
ON CONFLICT (tenant, conversation) DO UPDATE SET
  conversation_id = EXCLUDED.conversation_id, channel = EXCLUDED.channel, channel_name = EXCLUDED.channel_name,
  kinds = EXCLUDED.kinds, state = EXCLUDED.state, reason = EXCLUDED.reason`,
			l.Tenant, l.Conversation, l.ConversationID, l.Channel, l.ChannelName, []string{}, "pending", "", l.CreatedBy, nullTime(l.CreatedAt))
		return err
	})
}

func TestOldPutLinkCannotKeepAPermissionForAnotherChannel(t *testing.T) {
	s, dsn := newStore(t, Config{})
	pool, err := pgxpool.New(bg, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	link := core.LinkRecord{Tenant: "t1", Conversation: "talk", ConversationID: "c1", Channel: "C1", CreatedBy: "x", CreatedAt: time.Now()}
	all := func() map[string]core.TalkSettings {
		at := time.Now()
		return map[string]core.TalkSettings{
			core.PermTalk: {Mode: core.TalkAll, ChangedAt: at}, core.PermApprove: {Mode: core.TalkAll, ChangedAt: at},
			core.PermInstruct: {Mode: core.TalkSelected, ChangedAt: at, People: []core.TalkPerson{{SlackUser: "U9"}}},
		}
	}
	setup := func(t *testing.T) {
		t.Helper()
		if err := s.Put(bg, core.Org{Tenant: "t1", TenantSlug: "acme", TeamID: "T1", State: core.OrgConnected, SealedIdentity: []byte("x"), SealedBotToken: []byte("x")}); err != nil {
			t.Fatal(err)
		}
		if err := oldPutLink(bg, pool, link); err != nil {
			t.Fatal(err)
		}
		if err := s.SetPermissions(bg, "t1", "T1", "talk", all()); err != nil {
			t.Fatal(err)
		}
		if err := s.PutAgents(bg, "t1", "talk", []core.Agent{{Handle: "a", Session: "s", LastActive: time.Now()}}); err != nil {
			t.Fatal(err)
		}
	}
	left := func(t *testing.T) (modes [3]string, agents int) {
		t.Helper()
		for i, perm := range []string{core.PermTalk, core.PermApprove, core.PermInstruct} {
			p, err := s.Permission(bg, "t1", "talk", perm)
			if err != nil {
				t.Fatal(err)
			}
			modes[i] = p.Mode
		}
		l, err := s.AgentsOf(bg, "t1", "talk")
		if err != nil {
			t.Fatal(err)
		}
		return modes, len(l)
	}
	for name, c := range map[string]struct {
		change func(l *core.LinkRecord)
		kept   bool
	}{
		"another channel":         {func(l *core.LinkRecord) { l.Channel = "C2" }, false},
		"another conversation id": {func(l *core.LinkRecord) { l.ConversationID = "c2" }, false},
		"the same pair again":     {func(l *core.LinkRecord) { l.ChannelName = "renamed" }, true},
	} {
		t.Run(name, func(t *testing.T) {
			setup(t)
			defer func() { _ = s.Delete(bg, "t1") }()
			next := link
			c.change(&next)
			if err := oldPutLink(bg, pool, next); err != nil {
				t.Fatal(err)
			}
			modes, agents := left(t)
			if c.kept && (modes != [3]string{"all", "all", "selected"} || agents != 1) {
				t.Fatalf("a save of the same pair lost something: %v, %d agents", modes, agents)
			}
			if !c.kept && (modes != [3]string{"nobody", "nobody", "nobody"} || agents != 0) {
				t.Fatalf("the old PutLink left %v and %d agents for another channel", modes, agents)
			}
		})
	}
	t.Run("the old code deletes the link and puts it again", func(t *testing.T) {
		setup(t)
		defer func() { _ = s.Delete(bg, "t1") }()
		if _, err := pool.Exec(bg, `DELETE FROM links WHERE tenant = 't1' AND conversation = 'talk'`); err != nil {
			t.Fatal(err)
		}
		if err := oldPutLink(bg, pool, link); err != nil {
			t.Fatal(err)
		}
		if modes, agents := left(t); modes != [3]string{"nobody", "nobody", "nobody"} || agents != 0 {
			t.Fatalf("%v, %d agents", modes, agents)
		}
	})
}
