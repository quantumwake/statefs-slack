package core_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// SPEC-0008 §4: a conversation with kind rules refuses a post of the bridge.
// The bridge tells the person in private, and does not try again by itself.

const notAllowed = "does not allow this action"

func TestAMessageThatTheKindRulesRefuseIsDroppedOnce(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	r.conv.AllowKinds(r.link.ConversationID, "post.comment", "post.status")
	rows := len(r.rows())
	m := r.slack.Say("C1", "U1", "@coder-two fix the build")
	if got, err := r.in.HandleMessage(bg, m); err != nil || got != core.ResultDropped {
		t.Fatalf("HandleMessage = %v, %v", got, err)
	}
	r.said(t, notAllowed)

	// Allowed again: the message that was refused does not come back, and the
	// next one is carried.
	r.conv.AllowKinds(r.link.ConversationID)
	if _, err := r.in.CatchUp(bg, r.link); err != nil || len(r.rows()) != rows {
		t.Fatalf("CatchUp = %v, %d rows, want %d", err, len(r.rows()), rows)
	}
	wantRight(t, "the next message", r.carry(t, r.slack.Say("C1", "U1", "@coder-two now")), core.RightInstruct)
}

func TestAFormQuestionThatTheKindRulesRefuseSaysSo(t *testing.T) {
	r := newTalkRig(t)
	r.agent(t, "01J6AAAAAAAAAAAAAAAAAAAA10", "coder-two", sessP)
	r.conv.AllowKinds(r.link.ConversationID, "post.status")
	rows := len(r.rows())
	for range 2 {
		if err := r.in.Ask(bg, r.question("V1", "q")); err != nil {
			t.Fatalf("Ask = %v", err)
		}
	}
	up := r.slack.Updates()
	if len(r.rows()) != rows || len(r.whisper.Said()) != 1 || len(up) != 1 || !strings.Contains(up[0].Context, "not sent to the agent") {
		t.Fatalf("%d new rows, said %+v, updates %+v", len(r.rows())-rows, r.whisper.Said(), up)
	}
	r.said(t, notAllowed)
}

func TestAClickThatTheKindRulesRefuseCanBeMadeAgain(t *testing.T) {
	r := newApproveRig(t)
	d := r.askKind(t, "post.ask_approval", nil)
	r.conv.AllowKinds(r.link.ConversationID, "post.comment", "post.answer")
	r.decide(t, d)
	r.said(t, notAllowed)
	if len(r.answerRows()) != 0 || len(r.slack.Updates()) != 0 {
		t.Fatal("a refused click answered, or took the buttons away")
	}

	// An admin allows the kind, and the person decides otherwise.
	r.conv.AllowKinds(r.link.ConversationID, "post.decision")
	d.ID, d.Decided = "click/again", core.DecisionRefused
	r.decide(t, d)
	got := r.answerRows()
	if len(got) != 1 || slackInfo(got[0])["decision"] != core.DecisionRefused || len(r.slack.Updates()) != 1 {
		t.Fatalf("after the kind was allowed: %+v", got)
	}
}

func TestCheckBridgePostQuestionKind(t *testing.T) {
	for name, c := range map[string]struct {
		kind  string
		asked any // nil is no question_kind
		ok    bool
	}{
		"merge":                {"post.decision", "post.ask_merge", true},
		"approval":             {"post.decision", "post.ask_approval", true},
		"none":                 {"post.decision", nil, false},
		"not known":            {"post.decision", "post.ask_deploy", false},
		"an old question":      {"post.decision", "post.question", false},
		"not a string":         {"post.decision", []any{"post.ask_merge"}, false},
		"an old answer":        {"post.answer", nil, true},
		"an old answer, named": {"post.answer", "post.ask_merge", false},
	} {
		info := map[string]any{"member": "dana", "decision": "approved", "question": question1, "position": int64(3)}
		if c.asked != nil {
			info["question_kind"] = c.asked
		}
		p := core.Post{Kind: c.kind, Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP, ReplyTo: question1, Content: map[string]any{"slack": info}}
		if err := core.CheckBridgePost(p); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheKindsOfEachPermission(t *testing.T) {
	for perm, want := range map[string][]string{
		core.PermTalk: {"post.comment"}, core.PermInstruct: {"post.instruct"}, core.PermApprove: {"post.ask_approval", "post.decision"},
		core.PermMerge: {"post.ask_merge", "post.decision"}, core.PermRelease: {"post.ask_release", "post.decision"}, core.PermDelete: {"post.ask_delete", "post.decision"},
	} {
		if got := core.PermKinds(perm); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", perm, got, want)
		}
	}
}
