package postgres

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

func TestPeopleConformance(t *testing.T) {
	coretest.People(t, func(t *testing.T) coretest.PeopleEnv {
		s, _ := newStore(t, Config{})
		return coretest.PeopleEnv{O: s, P: s}
	})
}

func TestPeopleErrorsWhenTheDatabaseIsGone(t *testing.T) {
	s, _ := newStore(t, Config{})
	s.Close()
	_, person := s.Person(bg, "t", "T", "U")
	_, people := s.PeopleOf(bg, "t", "T")
	_, talk := s.Permission(bg, "t", "c", core.PermTalk)
	_, code := s.Code(bg, "h")
	_, take := s.TakeCode(bg, "h")
	_, prune := s.PruneCodes(bg, time.Now())
	for name, err := range map[string]error{
		"PutPerson": s.PutPerson(bg, core.Person{Tenant: "t"}), "Person": person, "PeopleOf": people,
		"DeletePerson": s.DeletePerson(bg, "t", "T", "U", ""), "Talk": talk, "SetTalk": s.SetPermissions(bg, "t", "T", "c", map[string]core.TalkSettings{core.PermTalk: {}}),
		"SaveCode": s.SaveCode(bg, core.ConnectCode{}), "Code": code, "TakeCode": take, "PruneCodes": prune,
	} {
		if err == nil || errors.Is(err, core.ErrNotFound) {
			t.Errorf("%s with no database = %v: it must not look like an empty answer", name, err)
		}
	}
}

// When the database is down, each call says so and nothing half is kept.
func TestPermissionsFailWhenTheDatabaseIsDown(t *testing.T) {
	s, dsn := newStore(t, Config{})
	if err := errors.Join(
		s.Put(bg, core.Org{Tenant: "t1", TenantSlug: "acme", TeamID: "T1", State: core.OrgConnected, SealedIdentity: []byte("x"), SealedBotToken: []byte("x")}),
		s.PutLink(bg, core.LinkRecord{Tenant: "t1", Conversation: "talk", ConversationID: "c1", Channel: "C1"}),
	); err != nil {
		t.Fatal(err)
	}
	all := map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedAt: time.Now()}, core.PermApprove: {Mode: core.TalkSelected, ChangedAt: time.Now(), People: []core.TalkPerson{{SlackUser: "U9"}}}}

	// a table that is not there: the change is all or nothing
	pool, err := pgxpool.New(bg, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	moved := 0
	for _, table := range []string{"link_approve_people", "link_approve"} {
		if _, err := pool.Exec(bg, `ALTER TABLE `+table+` RENAME TO gone`); err != nil {
			t.Fatal(err)
		}
		if err := s.SetPermissions(bg, "t1", "T1", "talk", all); err == nil {
			t.Fatalf("SetPermissions with no %s is no error", table)
		}
		if got, err := s.Permission(bg, "t1", "talk", core.PermTalk); err != nil || got.Mode != core.TalkNobody {
			t.Fatalf("half of a change was stored: %+v, %v", got, err)
		}
		if _, err := s.Permission(bg, "t1", "talk", core.PermApprove); err == nil {
			t.Fatal("Permission is no error")
		}
		if err := s.PutPerson(bg, core.Person{Tenant: "t1", Team: "T1", SlackUser: "U1", Member: "dana", ConnectedAt: time.Now()}); table == "link_approve_people" && err == nil {
			t.Fatal("PutPerson is no error")
		}
		// another channel each time: the trigger runs only for a change
		moved++
		if err := s.PutLink(bg, core.LinkRecord{Tenant: "t1", Conversation: "talk", ConversationID: "c1", Channel: fmt.Sprintf("C%d", 10+moved)}); table == "link_approve" && err == nil {
			t.Fatal("PutLink is no error")
		}
		if _, err := pool.Exec(bg, `ALTER TABLE gone RENAME TO `+table); err != nil {
			t.Fatal(err)
		}
	}
	// the table of the newer permissions, too
	for _, table := range []string{"link_rights_people", "link_rights"} {
		if _, err := pool.Exec(bg, `ALTER TABLE `+table+` RENAME TO gone`); err != nil {
			t.Fatal(err)
		}
		next := map[string]core.TalkSettings{core.PermInstruct: {Mode: core.TalkSelected, ChangedAt: time.Now(), People: []core.TalkPerson{{SlackUser: "U9"}}}, core.PermTalk: {Mode: core.TalkAll, ChangedAt: time.Now()}}
		if err := s.SetPermissions(bg, "t1", "T1", "talk", next); err == nil {
			t.Fatalf("SetPermissions with no %s is no error", table)
		}
		if got, err := s.Permission(bg, "t1", "talk", core.PermTalk); err != nil || got.Mode != core.TalkNobody {
			t.Fatalf("half of a change was stored: %+v, %v", got, err)
		}
		if _, err := s.Permission(bg, "t1", "talk", core.PermInstruct); err == nil {
			t.Fatal("Permission is no error")
		}
		if _, err := pool.Exec(bg, `ALTER TABLE gone RENAME TO `+table); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetPermissions(bg, "t1", "T1", "talk", all); err != nil {
		t.Fatal(err)
	}

	s.Close()
	_, errPeople := s.PeopleOf(bg, "t1", "T1")
	_, errAgents := s.AgentsOf(bg, "t1", "talk")
	for name, err := range map[string]error{"PeopleOf": errPeople, "AgentsOf": errAgents,
		"SetPermissions": s.SetPermissions(bg, "t1", "T1", "talk", all), "PutAgents": s.PutAgents(bg, "t1", "talk", []core.Agent{{Handle: "a", Session: "s", LastActive: time.Now()}})} {
		if err == nil {
			t.Errorf("%s with no database is no error", name)
		}
	}
}

// A version of the gateway that does not know the newer tables writes the
// agent list with INSERT ... SELECT FROM link_talk. It must still work after
// the migration that moved the list to the link.
func TestTheOldWorkerStillWritesTheAgentList(t *testing.T) {
	s, dsn := newStore(t, Config{})
	if err := errors.Join(
		s.Put(bg, core.Org{Tenant: "t1", TenantSlug: "acme", TeamID: "T1", State: core.OrgConnected, SealedIdentity: []byte("x"), SealedBotToken: []byte("x")}),
		s.PutLink(bg, core.LinkRecord{Tenant: "t1", Conversation: "talk", ConversationID: "c1", Channel: "C1"}),
		s.SetPermissions(bg, "t1", "T1", "talk", map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedAt: time.Now()}}),
	); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(bg, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(bg, `INSERT INTO link_agents (tenant, conversation, agents) SELECT tenant, conversation, $3 FROM link_talk WHERE tenant = $1 AND conversation = $2
ON CONFLICT (tenant, conversation) DO UPDATE SET agents = EXCLUDED.agents WHERE link_agents.agents <> EXCLUDED.agents`, "t1", "talk", []byte(`[{"handle":"a","session":"s","last_active":"2026-01-01T00:00:00Z"}]`)); err != nil {
		t.Fatal(err)
	}
	if l, err := s.AgentsOf(bg, "t1", "talk"); err != nil || len(l) != 1 {
		t.Fatalf("%v, %v", l, err)
	}
}
