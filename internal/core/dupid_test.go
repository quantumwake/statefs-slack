package core_test

import (
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// A writer chooses the event id of its own post. Only the first row of a
// conversation with an id may have buttons, and a decision names the
// position of the question that was really shown.

// twice writes two questions with one id: first "Merge #42 to main?" for
// sessP, then "Fix the typo in the README?" for sessR. It answers the
// clicks on the two messages.
func (r approveRig) twice(t *testing.T) (merge, typo core.Decision) {
	t.Helper()
	merge = r.asks(t, question1, func(p *core.Post) { p.Text, p.Session = "Merge #42 to main?", sessP })
	typo = r.asks(t, question1, func(p *core.Post) { p.Text, p.Session = "Fix the typo in the README?", sessR })
	return merge, typo
}

func (r approveRig) sentButtons() []string {
	var out []string
	for _, m := range r.slack.Sent() {
		out = append(out, m.Buttons)
	}
	return out
}

func answers(r approveRig) (n int) {
	for _, p := range r.rows() {
		if p.Kind == "post.answer" {
			n++
		}
	}
	return n
}

func TestOnlyTheFirstRowOfAnIdHasButtons(t *testing.T) {
	r := newApproveRig(t)
	merge, typo := r.twice(t)
	sent := r.slack.Sent()
	first, second := sent[len(sent)-2], sent[len(sent)-1]
	if first.Buttons != question1 || second.Buttons != "" || !strings.Contains(second.Context, "same id") {
		t.Fatalf("buttons: first %q, second %q (%q)", first.Buttons, second.Buttons, second.Context)
	}
	// a click on the second message (a button that was there before the update)
	r.decide(t, typo)
	if answers(r) != 0 {
		t.Fatal("a click on the duplicate answered an agent")
	}
	r.said(t, "cannot be answered")
	// the true question still works, and the answer names its position
	r.decide(t, merge)
	var got core.Post
	for _, p := range r.rows() {
		if p.Kind == "post.answer" {
			got = p
		}
	}
	if got.To != sessP || slackInfo(got)["position"] != int64(firstQuestionPosition(r)) {
		t.Fatalf("%+v", got)
	}
}

func firstQuestionPosition(r approveRig) int {
	for _, p := range r.rows() {
		if p.EventID == question1 {
			return int(p.Position)
		}
	}
	return -1
}

func TestTheFirstRowWinsInTheOtherOrderToo(t *testing.T) {
	r := newApproveRig(t)
	typo := r.asks(t, question1, func(p *core.Post) { p.Text, p.Session = "Fix the typo in the README?", sessR })
	merge := r.asks(t, question1, func(p *core.Post) { p.Text, p.Session = "Merge #42 to main?", sessP })
	r.decide(t, merge) // the later row: no answer
	if answers(r) != 0 {
		t.Fatal("the later row was answered")
	}
	r.decide(t, typo)
	if answers(r) != 1 {
		t.Fatal("the first row was not answered")
	}
}

func TestAnEarlierRowThatSlackNeverGotStillCounts(t *testing.T) {
	r := newApproveRig(t)
	// the first row has the id, and is a comment: it is not shown in Slack
	r.post(question1, "post.status", "an early row", func(p *core.Post) { p.Participant = "other" })
	d := r.asks(t, question1, func(p *core.Post) { p.Text, p.Session = "Merge #42 to main?", sessP })
	sent := r.slack.Sent()
	if sent[len(sent)-1].Buttons != "" {
		t.Fatalf("a question with a used id has buttons")
	}
	r.decide(t, d)
	if answers(r) != 0 {
		t.Fatal("answered")
	}
}

func TestADuplicateAfterARestartHasNoButtons(t *testing.T) {
	for name, firstSent := range map[string]bool{"the first row was shown": true, "the first row was not shown": false} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			if firstSent {
				r.asks(t, question1, func(p *core.Post) { p.Text, p.Session = "Merge #42 to main?", sessP })
			} else {
				r.post(question1, "post.status", "an early row", func(p *core.Post) { p.Participant = "other" })
				if _, err := r.out.Pump(bg, r.link); err != nil {
					t.Fatal(err)
				}
			}
			r.reload(t) // the state comes from the journal only
			typo := r.asks(t, question1, func(p *core.Post) { p.Text, p.Session = "Fix the typo in the README?", sessR })
			sent := r.slack.Sent()
			if sent[len(sent)-1].Buttons != "" {
				t.Fatalf("the duplicate has buttons after a restart")
			}
			r.decide(t, typo)
			if answers(r) != 0 {
				t.Fatal("a click on the duplicate answered an agent")
			}
		})
	}
}

// A button of before the update: its pair is in the journal, and the row it
// points to is not the first one with the id.
func TestAnOldButtonOfADuplicateIsRefused(t *testing.T) {
	r := newApproveRig(t)
	r.post(question1, "post.question", "Merge #42 to main?", func(p *core.Post) { p.Session, p.Tags, p.TSMs = sessP, []string{core.TagApprove}, 1 })
	r.post(question1, "post.question", "Fix the typo?", func(p *core.Post) { p.Session, p.Tags, p.TSMs = sessR, []string{core.TagApprove}, 2 })
	// older code showed both with buttons, and paired each
	rows := r.rows()
	var click core.Decision
	for _, p := range rows {
		m, err := r.slack.Post(bg, core.OutMessage{Channel: "C1", Markdown: p.Text, Fallback: p.Text, Buttons: p.EventID})
		if err != nil {
			t.Fatal(err)
		}
		r.state.Add(core.Pair{EventID: p.EventID, Conversation: "statefs", Channel: "C1", TS: m, Dir: core.DirOut, Position: p.Position, Session: p.Session})
		click = core.Decision{ID: "c" + m, Team: "T1", Channel: "C1", TS: m, User: "U1", Question: p.EventID, Decided: core.DecisionApproved, At: r.clock.Now()}
	}
	r.decide(t, click) // the last one: the duplicate
	if answers(r) != 0 {
		t.Fatal("a click on an old duplicate button answered an agent")
	}
}

func TestADecisionNeedsThePositionOfItsQuestion(t *testing.T) {
	post := core.Post{
		Kind: "post.answer", Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP, ReplyTo: question1,
		Content: map[string]any{"slack": map[string]any{"member": "dana", "decision": "approved", "decided_at": epoch, "question": question1, "position": int64(7)}},
	}
	if err := core.CheckBridgePost(post); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"missing": nil, "a string": "7", "negative": int64(-1), "a fraction": 1.5} {
		p := post
		p.Content = map[string]any{"slack": map[string]any{"member": "dana", "decision": "approved", "decided_at": epoch, "question": question1}}
		if v != nil {
			p.Content["slack"].(map[string]any)["position"] = v
		}
		if err := core.CheckBridgePost(p); err == nil {
			t.Errorf("%s: a decision with this position is allowed", name)
		}
	}
	// a number that came through JSON is a float64
	post.Content["slack"].(map[string]any)["position"] = float64(7)
	if err := core.CheckBridgePost(post); err != nil {
		t.Fatalf("float64: %v", err)
	}
}
