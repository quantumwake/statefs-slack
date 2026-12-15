package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs/client"

	statefsadapter "github.com/quantumwake/statefs-slack/internal/adapter/statefs"
	"github.com/quantumwake/statefs-slack/internal/app"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// The worker gives each organization its own rule, with its own tenant and
// workspace, and addresses nobody for the time that it was paused.
func TestTheWorkerAddressesForItsOwnOrganization(t *testing.T) {
	now := time.Now()
	clock := core.NewFakeClock(now)
	orgs := core.NewFakeOrgs()
	people := core.NewFakePeople(orgs)
	link := core.LinkRecord{Tenant: "t1", Conversation: "talk", ConversationID: "conv", Channel: "C1"}
	for _, err := range []error{
		orgs.Put(context.Background(), core.Org{Tenant: "t1", TenantSlug: "acme", TeamID: "T1"}), orgs.PutLink(context.Background(), link),
		people.PutPerson(context.Background(), core.Person{Tenant: "t1", Team: "T1", SlackUser: "U1", Member: "dana", ConnectedAt: now.Add(-time.Hour)}),
		people.SetPermissions(context.Background(), "t1", "T1", "talk", map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedAt: now.Add(-time.Hour)}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := newDirFake(t)
	token := dir.tenant("acme", false) // the seat of this test: acme-admin
	dir.seat("dana", "acme", seatFake{Kind: core.KindPerson})
	f := orgFactory{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	spec := app.OrgSpec{Org: core.Org{Tenant: "t1", TenantSlug: "acme", TeamID: "T1", State: core.OrgConnected, UpdatedAt: now.Add(-2 * time.Hour)}}
	conv := core.NewFakeConversations("seat")
	id := conv.Add("talk")
	if f.addresser(spec, nil, "seat", conv, clock) != nil {
		t.Fatal("a worker with no people addresses messages")
	}
	f.people, f.admins = people, statefsadapter.NewAdmins(dir.srv.URL, nil)
	sc := client.New(dir.srv.URL, "", nil)
	sc.Bearer = token
	// A typed name by a connected person: the private answer tells how far
	// the rule went.
	ask := func(spec app.OrgSpec, at time.Time) string {
		t.Helper()
		a := f.addresser(spec, sc, "acme-admin", conv, clock)
		m := core.Message{Team: "T1", Channel: "C1", User: "U1", Text: "@x hi", TS: core.TSOf(at)}
		found, err := a.Find(context.Background(), core.Link{Conversation: "talk", ConversationID: id, Channel: "C1"}, m, "UBOT", core.NewState(0, 0, clock))
		if err != nil {
			t.Fatal(err)
		}
		return found.Note
	}
	later := now.Add(time.Minute)
	running := ask(spec, later)
	if !strings.Contains(running, "No agent") {
		t.Fatalf("a person who may talk gets %q", running)
	}
	paused := spec
	paused.Org.State = core.OrgPaused
	if before := ask(paused, now.Add(-time.Minute)); !strings.Contains(before, "older than your permission") {
		t.Fatalf("a message of the pause is not refused as old: %q", before)
	}
	other := spec
	other.Org.TeamID = "T2"
	if got := ask(other, later); !strings.Contains(got, "/statefs connect") {
		t.Fatalf("a person of another workspace gets %q", got)
	}
}
