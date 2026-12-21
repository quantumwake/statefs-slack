package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	slackadapter "github.com/quantumwake/statefs-slack/internal/adapter/slack"
	"github.com/quantumwake/statefs-slack/internal/app"
	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

// In a workspace with its own Slack app, /statefs, its form and the buttons
// come over Socket Mode: the worker's desk answers, and the question and the
// click are in the inbox for the same bridge.
func TestOwnAppPeopleOverTheSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fs := fakeslack.New()
	t.Cleanup(fs.Close)
	fs.AddChannel(fakeslack.Channel{ID: "C1", Name: "general", Member: true})
	now, sealer, orgs := time.Now(), core.NewFakeSealer("k1"), core.NewFakeOrgs()
	people, inbox := core.NewFakePeople(orgs), core.NewFakeInbox()
	seal := func(field, plain string) []byte {
		b, err := sealer.Seal("t1", field, []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	org := core.Org{Tenant: "t1", TenantSlug: "acme", TeamID: "T0FAKE", State: core.OrgConnected,
		SealedBotToken: seal(core.FieldBotToken, "xoxb-test"), SealedAppToken: seal(core.FieldAppToken, "xapp-1")}
	const agent, question = "11111111-aaaa-4aaa-8aaa-000000000001", "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	for _, err := range []error{
		orgs.Put(ctx, org), orgs.PutLink(ctx, core.LinkRecord{Tenant: "t1", Conversation: "talk", ConversationID: "conv", Channel: "C1"}),
		people.PutPerson(ctx, core.Person{Tenant: "t1", Team: "T0FAKE", SlackUser: "U1", Member: "dana", ConnectedAt: now}),
		people.SetPermissions(ctx, "t1", "T0FAKE", "talk", map[string]core.TalkSettings{core.PermTalk: {Mode: core.TalkAll, ChangedAt: now}}),
		people.PutAgents(ctx, "t1", "talk", []core.Agent{{Handle: "coder-two", Session: agent, LastActive: now}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	check := slackadapter.NewChecker(slackadapter.CheckerConfig{APIURL: fs.URL})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	f := orgFactory{log: log, inbox: inbox, people: people,
		desk: core.NewPeopleDesk(orgs, people, sealer, check, nil, nil, connectPage("https://home.example.com"), core.SystemClock{}).WithAsk(check, inbox).WithOwnApps()}
	sl := slackadapter.NewClient(slackadapter.ClientConfig{APIURL: fs.URL, BotToken: "xoxb-test"})
	// No link runs, so the bridge leaves the question in the inbox.
	in := core.NewInbound(core.InboundConfig{State: core.NewState(0, 0, core.SystemClock{})}, core.NewFakeConversations("seat"), core.NewFakeSlack(now), core.NewFakeJournal(), core.SystemClock{})
	l := f.listener(sl, in, app.OrgSpec{Org: org, AppToken: "xapp-1"}, log)
	ran := make(chan error, 1)
	go func() { ran <- l.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-ran })
	for deadline := now.Add(10 * time.Second); !l.Connected(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the listeners did not connect")
		}
	}

	say := func(user, text string) string {
		t.Helper()
		answer, ok := fs.Envelope("slash_commands", fs.CommandPayload("C1", user, text), 5*time.Second)
		if !ok {
			t.Fatalf("/statefs %s got no ack", text)
		}
		return answer
	}
	if got := say("U2", "connect"); !strings.Contains(got, "https://home.example.com/plugins/slack/connect#code=") {
		t.Fatalf("connect: %s", got)
	}
	if got := say("U2", "ask"); !strings.Contains(got, "/statefs connect") {
		t.Fatalf("ask by a person who is not connected: %s", got)
	}
	if got := say("U1", "ask"); got != "" {
		t.Fatalf("ask: %s", got)
	}
	open, ok := fs.FormOf("U1")
	if !ok {
		t.Fatal("no form opened")
	}
	sent, err := open.Submission("T0FAKE", "coder-two", "what is up?")
	if err != nil {
		t.Fatal(err)
	}
	if answer, ok := fs.Envelope("interactive", json.RawMessage(sent), 5*time.Second); !ok || answer != "" || inbox.Len() != 1 {
		t.Fatalf("the form: %q, acked %v, %d rows", answer, ok, inbox.Len())
	}

	// A question shows its buttons, and a click on one is stored.
	if b := f.buttons(sl, org); b == nil || !b() {
		t.Fatal("an app with the command has no buttons")
	}
	ts, err := sl.Post(ctx, core.OutMessage{Channel: "C1", Markdown: "May I merge?", Fallback: "May I merge?", Buttons: question})
	if err != nil {
		t.Fatal(err)
	}
	click, err := fs.Click("C1", ts, "U1", "Approve")
	if err != nil {
		t.Fatal(err)
	}
	if answer, ok := fs.Envelope("interactive", json.RawMessage(click), 5*time.Second); !ok || answer != "" || inbox.Len() < 1 {
		t.Fatalf("the click: %q, acked %v, %d rows", answer, ok, inbox.Len())
	}

	// Refuse opens the form for the reason, and the sent form is stored.
	rows := inbox.Len()
	if click, err = fs.Click("C1", ts, "U1", "Refuse"); err != nil {
		t.Fatal(err)
	}
	if answer, ok := fs.Envelope("interactive", json.RawMessage(click), 5*time.Second); !ok || answer != "" || inbox.Len() != rows {
		t.Fatalf("the click on Refuse: %q, acked %v, %d rows", answer, ok, inbox.Len()-rows)
	}
	if open, ok = fs.FormOf("U1"); !ok || open.View.Title.Text != "Refuse" {
		t.Fatalf("the form of Refuse: %+v, %v", open.View, ok)
	}
	for reason, want := range map[string]string{"the key is AKIAIOSFODNN7EXAMPLE": `"response_action":"errors"`, "not today": ""} {
		if sent, err = open.Submission("T0FAKE", "", reason); err != nil {
			t.Fatal(err)
		}
		if answer, ok := fs.Envelope("interactive", json.RawMessage(sent), 5*time.Second); !ok || !strings.Contains(answer, want) || (want == "") != (answer == "") {
			t.Fatalf("%q: %q, acked %v", reason, answer, ok)
		}
	}
	if inbox.Len() != rows+1 {
		t.Fatalf("%d rows for the refusal", inbox.Len()-rows)
	}
}

// An own app from before /statefs has no scope for it: a button there would
// do nothing.
func TestWhoGetsButtons(t *testing.T) {
	fs := fakeslack.New()
	t.Cleanup(fs.Close)
	sl := slackadapter.NewClient(slackadapter.ClientConfig{APIURL: fs.URL, BotToken: "xoxb-test"})
	own, installed := core.Org{SealedAppToken: []byte("x")}, core.Org{}
	people, desk := core.NewFakePeople(core.NewFakeOrgs()), &core.PeopleDesk{}
	on := func(f orgFactory, o core.Org) bool { b := f.buttons(sl, o); return b != nil && b() }
	fs.SetScopes("chat:write")
	if _, err := sl.Team(context.Background()); err != nil {
		t.Fatal(err)
	}
	if on(orgFactory{desk: desk}, installed) || !on(orgFactory{people: people}, installed) || on(orgFactory{people: people}, own) || on(orgFactory{people: people, desk: desk}, own) {
		t.Fatal("the buttons are wrong before the command is in the app")
	}
	fs.SetScopes("chat:write", "commands") // the admin installed the app again
	fs.AddChannel(fakeslack.Channel{ID: "C1", Name: "general", Member: true})
	if _, err := sl.Channel(context.Background(), "C1"); err != nil {
		t.Fatal(err)
	}
	if !on(orgFactory{people: people, desk: desk}, own) {
		t.Fatal("no buttons with the command in the app")
	}
}

// With home's address and no statefs Slack app, the API serves the people
// and the permissions, and none of Slack's routes.
func TestPeopleWithNoStatefsApp(t *testing.T) {
	orgs := core.NewFakeOrgs()
	a := newTestAPIWithApp(t, newDirFake(t).srv.URL, &slackApp{homeURL: "https://home.example.com", inbox: core.NewFakeInbox(), people: core.NewFakePeople(orgs)})
	for path, want := range map[string]int{"/v1/slack/people": 401, "/v1/slack/install": 404, "/slack/commands": 404, "/slack/interactions": 404, "/slack/events": 404} {
		method := http.MethodPost
		if want == 401 {
			method = http.MethodGet
		}
		req, err := http.NewRequest(method, a.srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s %s = %d, want %d", method, path, resp.StatusCode, want)
		}
	}
	if err := (slackAppFlags{HomeURL: "http://home.example.com"}).validate(); err == nil {
		t.Error("a home address with no TLS is taken")
	}
	if err := (slackAppFlags{HomeURL: "https://home.example.com"}).validate(); err != nil {
		t.Error(err)
	}
}
