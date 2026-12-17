package gatewayhttp_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// worker plays the worker's check of the link of conversation once it is
// stored: it reports state and reason, as the worker does.
func (a *api) worker(t *testing.T, conversation, state, reason string) {
	t.Helper()
	go func() {
		for range 200 {
			links, _ := a.orgs.Links(context.Background(), "ta")
			for _, l := range links {
				if l.Conversation == conversation && l.State == core.LinkPending {
					_ = a.orgs.SetLinkState(context.Background(), "ta", conversation, state, reason)
					return
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

// home sends the namespace id with the name (the home review's B4): the
// gateway stores it, and the worker checks the link by it.
func TestAddLinkStoresTheConversationID(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	a.worker(t, "talk", core.LinkRunning, "")
	r := a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"ns-0001","channel":"C1"}`)
	if m := r.json(t); r.status != 200 || m["state"] != "running" {
		t.Fatalf("add: %d %s", r.status, r.body)
	}
	links, _ := a.orgs.Links(context.Background(), "ta")
	if len(links) != 1 || links[0].ConversationID != "ns-0001" {
		t.Fatalf("stored %+v", links)
	}
	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"ns 1","channel":"C1"}`), 400, "bad_request")
}

// The id's name is not the name home sent: 400 conversation_mismatch, and
// the refused link is not kept.
func TestAddLinkRefusesAConversationMismatch(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	a.worker(t, "talk", core.LinkRefused, "conversation_mismatch")
	wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"ns-0002","channel":"C1"}`), 400, "conversation_mismatch")
	if links, _ := a.orgs.Links(context.Background(), "ta"); len(links) != 0 {
		t.Fatalf("the refused link was kept: %+v", links)
	}
}

// An admin changes the kinds of a link: the same pair with another list. It
// works also for a link that has no conversation id, and GET /v1/slack shows
// the list.
func TestAddLinkAgainChangesItsKinds(t *testing.T) {
	for _, id := range []string{"", "ns-0001"} {
		t.Run("id "+id, func(t *testing.T) {
			a := newAPI(t, nil)
			a.connect(t, "admin-a", "xoxb-a", "xapp-a")
			post := func(kinds string) {
				t.Helper()
				a.worker(t, "talk", core.LinkRunning, "")
				r := a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"`+id+`","channel":"C1","kinds":`+kinds+`}`)
				if m := r.json(t); r.status != 200 || m["state"] != "running" {
					t.Fatalf("kinds %s: %d %s", kinds, r.status, r.body)
				}
			}
			for _, kinds := range []string{`[]`, `["post.question","post.claim","post.move"]`, `[]`} {
				post(kinds)
				var st struct {
					Links []struct {
						ConversationID string          `json:"conversation_id"`
						Kinds          json.RawMessage `json:"kinds"`
					} `json:"links"`
				}
				if err := json.Unmarshal(a.call(t, "GET", "/v1/slack", "admin-a", "").body, &st); err != nil {
					t.Fatal(err)
				}
				if len(st.Links) != 1 || string(st.Links[0].Kinds) != kinds || st.Links[0].ConversationID != id {
					t.Fatalf("want the kinds %s: %+v", kinds, st.Links)
				}
			}
			wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"`+id+`","channel":"C1","kinds":["post.decision"]}`), 400, "bad_request")
		})
	}
}

// A page offers the kinds of the description: the gateway takes each of them,
// and the list of all of them.
func TestThePluginSaysWhichKindsALinkCanSelect(t *testing.T) {
	a := newAPI(t, nil)
	var p struct {
		Version int      `json:"version"`
		Out     []string `json:"out_kinds"`
		Default []string `json:"out_kinds_default"`
	}
	if err := json.Unmarshal(a.call(t, "GET", "/v1/plugin", "", "").body, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Out) != 12 || !slices.Contains(p.Out, "post.move") || slices.Contains(p.Out, "post.decision") || p.Version != 3 {
		t.Fatalf("version %d, out_kinds %v", p.Version, p.Out)
	}
	if !slices.Equal(p.Default, core.TalkKinds) || !slices.Equal(p.Out[:len(p.Default)], p.Default) {
		t.Fatalf("out_kinds_default %v, out_kinds %v", p.Default, p.Out)
	}
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	a.worker(t, "talk", core.LinkRunning, "")
	kinds, _ := json.Marshal(p.Out)
	if r := a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","channel":"C1","kinds":`+string(kinds)+`}`); r.status != 200 {
		t.Fatalf("every offered kind: %d %s", r.status, r.body)
	}
}

// The statefs channel of a link got another name. Other kinds do not remove
// the link: its permissions would go with it.
func TestOtherKindsDoNotRemoveALinkWithAMismatch(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	a.worker(t, "talk", core.LinkRunning, "")
	a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"ns-0001","channel":"C1"}`)
	a.worker(t, "talk", core.LinkRefused, "conversation_mismatch")
	r := a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"ns-0001","channel":"C1","kinds":["post.claim"]}`)
	if m := r.json(t); r.status != 200 || m["state"] != "refused" || m["reason"] != "conversation_mismatch" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if links, _ := a.orgs.Links(context.Background(), "ta"); len(links) != 1 {
		t.Fatalf("the link is gone: %+v", links)
	}
	// Another id or another channel is a new link, with no permissions.
	for _, body := range []string{`{"conversation":"talk","conversation_id":"ns-0002","channel":"C1"}`, `{"conversation":"talk","conversation_id":"ns-0002","channel":"C2"}`} {
		a.worker(t, "talk", core.LinkRefused, "conversation_mismatch")
		wantError(t, a.call(t, "POST", "/v1/slack/links", "admin-a", body), 400, "conversation_mismatch")
		if links, _ := a.orgs.Links(context.Background(), "ta"); len(links) != 0 {
			t.Fatalf("%s: the refused link was kept: %+v", body, links)
		}
		a.worker(t, "talk", core.LinkRunning, "")
		a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"ns-0002","channel":"C1"}`)
	}
}

func TestPluginLinkAddSendsTheConversationID(t *testing.T) {
	a := newAPI(t, nil)
	var p struct {
		LinkActions map[string]struct {
			Body []struct{ Name, Source string } `json:"body"`
		} `json:"link_actions"`
		Reasons map[string]string `json:"reasons"`
		Errors  map[string]string `json:"errors"`
	}
	if err := json.Unmarshal(a.call(t, "GET", "/v1/plugin", "", "").body, &p); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range p.LinkActions["add"].Body {
		names = append(names, b.Name)
	}
	if len(names) != 3 || names[0] != "conversation" || names[1] != "conversation_id" || names[2] != "channel" {
		t.Fatalf("link_actions.add.body = %v, want conversation, conversation_id, channel", names)
	}
	if p.Errors["conversation_mismatch"] == "" || p.Reasons["conversation_mismatch"] == "" {
		t.Fatal("the description has no words for conversation_mismatch")
	}
}

// GET /v1/slack names the conversation_id of a link when it is known, so
// that home can revoke slack-gateway's grant by id; a link made by name
// alone has none.
func TestStateNamesTheConversationIDOfALink(t *testing.T) {
	a := newAPI(t, nil)
	a.connect(t, "admin-a", "xoxb-a", "xapp-a")
	a.worker(t, "talk", core.LinkRunning, "")
	if r := a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"talk","conversation_id":"ns-0001","channel":"C1"}`); r.status != 200 {
		t.Fatalf("add: %d %s", r.status, r.body)
	}
	a.worker(t, "old", core.LinkRunning, "")
	if r := a.call(t, "POST", "/v1/slack/links", "admin-a", `{"conversation":"old","channel":"C2"}`); r.status != 200 {
		t.Fatalf("add by name: %d %s", r.status, r.body)
	}
	links := a.call(t, "GET", "/v1/slack", "admin-a", "").json(t)["links"].([]any)
	byName := map[string]map[string]any{}
	for _, l := range links {
		m := l.(map[string]any)
		byName[m["conversation"].(string)] = m
	}
	if byName["talk"]["conversation_id"] != "ns-0001" {
		t.Fatalf("the link by id: %v", byName["talk"])
	}
	if _, ok := byName["old"]["conversation_id"]; ok {
		t.Fatalf("a link by name has a conversation_id: %v", byName["old"])
	}
}
