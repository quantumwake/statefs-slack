package core_test

import (
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// SPEC-0008 §3 and §9 step 4: the gateway reads a question whose kind says
// what it asks for, and answers it with a post.decision that names that kind.

// askKind makes an agent ask with a post.ask_… kind, and no tag approve.
func (r approveRig) askKind(t *testing.T, kind string, content map[string]any) core.Decision {
	t.Helper()
	return r.asks(t, question1, func(p *core.Post) { p.Kind, p.Tags, p.Content = kind, nil, content })
}

func TestTheKindOfAQuestionSaysWhichPermissionItNeeds(t *testing.T) {
	for kind, c := range map[string]struct{ perm, line string }{
		"post.ask_approval": {"", "question"},
		"post.ask_merge":    {core.PermMerge, "Needs: Merge · question"},
		"post.ask_release":  {core.PermRelease, "Needs: Release · question"},
		"post.ask_delete":   {core.PermDelete, "Needs: Delete · question"},
	} {
		t.Run(kind, func(t *testing.T) {
			r := newApproveRig(t)
			d := r.askKind(t, kind, actionContent(c.perm))
			sent := r.slack.Sent()
			if m := sent[len(sent)-1]; m.Buttons != question1 || !strings.HasPrefix(m.Context, c.line) {
				t.Fatalf("the question in Slack: %+v", m)
			}

			r.decide(t, d) // U1 has only Approve
			if c.perm != "" {
				if len(r.answerRows()) != 0 {
					t.Fatal("Approve alone answered a question that needs more")
				}
				r.set(t, core.PermInstruct, core.TalkAll, t0)
				r.set(t, c.perm, core.TalkAll, t0)
				r.decide(t, d)
			}

			got := r.answerRows()
			if len(got) != 1 {
				t.Fatalf("%d answers", len(got))
			}
			info := got[0].Content["slack"].(map[string]any)
			_, needs := info["needs"]
			if got[0].Kind != "post.decision" || info["question_kind"] != kind || info["decision"] != core.DecisionApproved || needs {
				t.Errorf("the answer: %+v", info)
			}
		})
	}
}

// A question that the gateway cannot name is shown, has no buttons, and a
// click with a forged button answers nothing, for a person with each right.
func TestAnAskThatIsNotKnownIsNeverAnswered(t *testing.T) {
	for name, c := range map[string]struct {
		kind    string
		content map[string]any
	}{
		"an unknown kind":         {"post.ask_deploy", nil},
		"another letter case":     {"post.ask_Merge", nil},
		"only the prefix":         {"post.ask_", nil},
		"needs says another":      {"post.ask_approval", map[string]any{"needs": "delete"}},
		"needs is of other type":  {"post.ask_merge", map[string]any{"needs": []any{"merge"}}},
		"needs is misspelled":     {"post.ask_merge", map[string]any{"Needs": "merge"}},
		"content cannot be read":  {"post.ask_merge", map[string]any{"unreadable": true}},
		"an unknown needs":        {"post.ask_merge", map[string]any{"needs": "deploy"}},
		"unknown kind, and needs": {"post.ask_deploy", map[string]any{"needs": "merge"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			for _, perm := range []string{core.PermInstruct, core.PermMerge, core.PermRelease, core.PermDelete} {
				r.set(t, perm, core.TalkAll, t0)
			}
			d := r.askKind(t, c.kind, c.content)
			sent := r.slack.Sent()
			if m := sent[len(sent)-1]; m.Buttons != "" || !strings.HasPrefix(m.Context, "No buttons") {
				t.Errorf("in Slack: %+v", m)
			}
			r.decide(t, d)
			if n := len(r.answerRows()); n != 0 {
				t.Errorf("%d answers", n)
			}
		})
	}
}

// The same needs in both places is fine: an agent can send both forms.
func TestAnAskKindWithTheSameNeedsIsAnswered(t *testing.T) {
	p := core.Post{Kind: "post.ask_merge", Content: map[string]any{"needs": "merge"}}
	if needs, ok := core.ApprovalNeeds(p); needs != "merge" || !ok {
		t.Errorf("%q %v", needs, ok)
	}
}

// A question of a row with no full session id has nobody to answer.
func TestAnAskWithNoSessionHasNoButtons(t *testing.T) {
	if core.IsApprovalQuestion(core.Post{Kind: "post.ask_merge", Session: "coder"}) {
		t.Error("a short session can be answered")
	}
}

// A link that takes questions takes the new form too, and a link that does
// not take questions does not.
func TestAnAskGoesWhereAQuestionGoes(t *testing.T) {
	for name, c := range map[string]struct {
		kinds []string
		goes  bool
	}{
		"the default": {nil, true},
		"questions":   {[]string{"post.question"}, true},
		"all":         {[]string{"all"}, true},
		"the kind":    {[]string{"post.ask_merge"}, true},
		"only status": {[]string{"post.status"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			r.link.Kinds = c.kinds
			before := len(r.slack.Sent())
			r.post(question1, "post.ask_merge", "Merge #42?", func(p *core.Post) { p.Session, p.TSMs = sessP, r.clock.Now().UnixMilli() })
			if _, err := r.out.Pump(bg, r.link); err != nil {
				t.Fatal(err)
			}
			if got := len(r.slack.Sent()) > before; got != c.goes {
				t.Errorf("sent = %v, want %v", got, c.goes)
			}
		})
	}
}
