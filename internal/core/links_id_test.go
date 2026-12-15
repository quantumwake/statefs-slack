package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// home sends the namespace id of the statefs channel with its name (the
// home review's B4): two channels can have one name. A link with an id is
// checked by that id, and its name must be the id's name.
func TestLinksCheckByTheConversationsID(t *testing.T) {
	conv := core.NewFakeConversations("b")
	talk := conv.Add("talk")
	other := conv.Add("other")
	closed := conv.Add("closed")
	conv.Deny("closed", true)
	slack := core.NewFakeSlack(t0)
	slack.AddChannel(core.Channel{ID: "CPUB", Name: "pub", Member: true})
	k := core.NewLinks(conv, slack)
	ctx := context.Background()

	got, err := k.Check(ctx, core.Link{Conversation: "talk", ConversationID: talk, Channel: "CPUB"})
	if err != nil || got.ConversationID != talk {
		t.Fatalf("Check by id = %+v, %v", got, err)
	}
	for name, c := range map[string]struct {
		l    core.Link
		want error
	}{
		"the id of another name":   {core.Link{Conversation: "talk", ConversationID: other, Channel: "CPUB"}, core.ErrConversationMismatch},
		"an id of no conversation": {core.Link{Conversation: "talk", ConversationID: "conv-999", Channel: "CPUB"}, core.ErrNotFound},
		"an id with no access":     {core.Link{Conversation: "closed", ConversationID: closed, Channel: "CPUB"}, core.ErrNoAccess},
	} {
		if _, err := k.Check(ctx, c.l); !errors.Is(err, c.want) {
			t.Errorf("%s: Check = %v, want %v", name, err, c.want)
		}
	}
	if r := core.Reason(core.ErrConversationMismatch); r != "conversation_mismatch" {
		t.Fatalf("Reason = %q", r)
	}
}

func TestLinkAdminStoresTheConversationsID(t *testing.T) {
	ctx := context.Background()
	g := newGateway(t)
	if _, err := g.connect.Connect(ctx, g.who, g.req()); err != nil {
		t.Fatal(err)
	}
	rec, err := g.links.AddByID(ctx, g.who, "talk", " ns-0001 ", "C1", nil)
	if err != nil || rec.ConversationID != "ns-0001" {
		t.Fatalf("AddByID = %+v, %v", rec, err)
	}
	links, _ := g.orgs.Links(ctx, "t1")
	if len(links) != 1 || links[0].ConversationID != "ns-0001" || links[0].State != core.LinkPending {
		t.Fatalf("stored %+v", links)
	}
	// the same name and channel with another id is a change, not a repeat
	_ = g.orgs.SetLinkState(ctx, "t1", "talk", core.LinkRunning, "")
	rec, err = g.links.AddByID(ctx, g.who, "talk", "ns-0002", "C1", nil)
	if err != nil || rec.State != core.LinkPending || rec.ConversationID != "ns-0002" {
		t.Fatalf("AddByID with another id = %+v, %v", rec, err)
	}
	// an id with a space is not an id
	if _, err := g.links.AddByID(ctx, g.who, "talk", "ns 1", "C1", nil); !errors.Is(err, core.ErrBadInput) {
		t.Fatalf("AddByID with a bad id = %v", err)
	}
	// Add is AddByID with no id: the name is resolved, as before
	rec, err = g.links.Add(ctx, g.who, "talk", "C1", nil)
	if err != nil || rec.ConversationID != "" {
		t.Fatalf("Add = %+v, %v", rec, err)
	}
}
