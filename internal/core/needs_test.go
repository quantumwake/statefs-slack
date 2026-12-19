package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// SPEC-0007 §1 and §3: Merge, Release and Delete, and the needs of a
// question.

// needsAsk makes an agent ask a question that holds content.needs = needs.
func (r approveRig) needsAsk(t *testing.T, id string, needs any) core.Decision {
	t.Helper()
	return r.asks(t, id, func(p *core.Post) {
		p.Content = map[string]any{"needs": needs}
		if word, _ := needs.(string); actionContent(word) != nil {
			p.Content["action"] = actionOf(word)
		}
	})
}

func (r approveRig) answerRows() (out []core.Post) {
	for _, p := range r.rows() {
		if p.Kind == "post.answer" || p.Kind == "post.decision" {
			out = append(out, p)
		}
	}
	return out
}

func TestOnlyThePermissionThatAQuestionNeedsApprovesIt(t *testing.T) {
	dana := core.TalkPerson{SlackUser: "U1", Member: "dana"}
	for name, c := range map[string]struct {
		set      func(t *testing.T, r approveRig)
		decided  string
		answered bool
		said     string
	}{
		"Approve only":  {func(t *testing.T, r approveRig) {}, core.DecisionApproved, false, "needs Merge"},
		"Instruct only": {func(t *testing.T, r approveRig) { r.set(t, core.PermInstruct, core.TalkAll, t0) }, core.DecisionApproved, false, "needs Merge"},
		"Instruct and Approve": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermApprove, core.TalkAll, t0)
		}, core.DecisionApproved, false, "needs Merge"},
		"Merge without Instruct": {func(t *testing.T, r approveRig) { r.set(t, core.PermMerge, core.TalkAll, t0) }, core.DecisionApproved, false, "needs Merge"},
		"Merge and Instruct": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermMerge, core.TalkAll, t0)
		}, core.DecisionApproved, true, ""},
		"Merge selected": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermInstruct, core.TalkSelected, t0, dana)
			r.set(t, core.PermMerge, core.TalkSelected, t0, dana)
		}, core.DecisionApproved, true, ""},
		"Merge selected, stopped": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermMerge, core.TalkSelected, t0, dana)
			r.connect(t, "U1", "eve", t0)
		}, core.DecisionApproved, false, "needs Merge"},
		"Delete, not Merge": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermDelete, core.TalkAll, t0)
		}, core.DecisionApproved, false, "needs Merge"},
		"Merge, and Instruct was removed": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermMerge, core.TalkAll, t0)
			r.set(t, core.PermInstruct, core.TalkNobody, t0.Add(time.Minute))
		}, core.DecisionApproved, false, "needs Merge"},
		"Instruct newer than the click": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermMerge, core.TalkAll, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0.Add(3*time.Hour))
		}, core.DecisionApproved, false, "older than your permission"},
		"Merge newer than the click": {func(t *testing.T, r approveRig) {
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermMerge, core.TalkAll, t0.Add(3*time.Hour))
		}, core.DecisionApproved, false, "older than your permission"},
		// A refusal is the safe side: whoever may answer a usual question may refuse.
		"Refuse with Approve only": {func(t *testing.T, r approveRig) {}, core.DecisionRefused, true, ""},
		"Refuse with Instruct only": {func(t *testing.T, r approveRig) {
			r.approve(t, core.TalkNobody, t0)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
		}, core.DecisionRefused, true, ""},
		"Refuse with Merge only": {func(t *testing.T, r approveRig) {
			r.approve(t, core.TalkNobody, t0)
			r.set(t, core.PermMerge, core.TalkAll, t0)
		}, core.DecisionRefused, false, "cannot approve"},
		"Refuse with Talk only": {func(t *testing.T, r approveRig) {
			r.approve(t, core.TalkNobody, t0)
			r.talk(t, core.TalkAll, t0)
		}, core.DecisionRefused, false, "cannot approve"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			c.set(t, r)
			r.restart(t)
			d := r.needsAsk(t, question1, core.PermMerge)
			d.Decided = c.decided
			r.decide(t, d)
			got := r.answerRows()
			if (len(got) == 1) != c.answered {
				t.Fatalf("%d answers, want answered = %v", len(got), c.answered)
			}
			if !c.answered {
				r.said(t, c.said)
				return
			}
			info := slackInfo(got[0])
			if info["needs"] != core.PermMerge || info["decision"] != c.decided || info["position"] == nil {
				t.Fatalf("the answer: %+v", info)
			}
		})
	}
}

func TestAUsualQuestionHasNoNeeds(t *testing.T) {
	r := newApproveRig(t)
	d := r.asks(t, question1, nil)
	r.decide(t, d)
	got := r.answerRows()
	if len(got) != 1 {
		t.Fatalf("%d answers", len(got))
	}
	if _, has := slackInfo(got[0])["needs"]; has {
		t.Fatalf("a usual answer has a needs: %+v", slackInfo(got[0]))
	}
}

func TestTheMessageShowsWhatTheQuestionNeeds(t *testing.T) {
	for needs, label := range map[string]string{"merge": "Merge", "release": "Release", "delete": "Delete"} {
		r := newApproveRig(t)
		r.needsAsk(t, question1, needs)
		m := r.slack.Sent()[len(r.slack.Sent())-1]
		if m.Buttons != question1 || !strings.Contains(m.Context, "Needs: "+label) {
			t.Fatalf("%s: %+v", needs, m)
		}
	}
}

// A needs that is not a known string is never a usual approval: no buttons,
// and a click that comes anyway is refused.
func TestAnUnknownNeedsFailsClosed(t *testing.T) {
	for name, needs := range map[string]any{
		"another word": "deploy", "another letter case": "Merge", "all capitals": "MERGE", "a space": "merge ", "empty": "",
		"a number": int64(1), "a list": []any{"merge"}, "a list of a word": []string{"merge"}, "null": nil, "an object": map[string]any{"merge": true},
		"the text of JSON": `"merge"`, "true": true,
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, core.PermMerge, core.TalkAll, t0)
			r.set(t, core.PermApprove, core.TalkAll, t0)
			r.restart(t)
			d := r.needsAsk(t, question1, needs)
			m := r.slack.Sent()[len(r.slack.Sent())-1]
			if m.Buttons != "" || !strings.Contains(m.Context, "No buttons") {
				t.Fatalf("a question with this needs has buttons: %+v", m)
			}
			for _, decided := range []string{core.DecisionApproved, core.DecisionRefused} {
				d.Decided = decided
				d.ID += "x"
				r.decide(t, d)
			}
			if len(r.answerRows()) != 0 {
				t.Fatal("a click on a question with an unknown needs answered an agent")
			}
			r.said(t, "does not know")
		})
	}
}

// A key that differs from "needs" only by letter case or spaces is read as
// no needs by a lazy client, so statefs must not read it as a usual question.
func TestAKeyLikeNeedsFailsClosed(t *testing.T) {
	for _, key := range []string{"Needs", "NEEDS", "needs ", " needs", "need\u017f"} {
		t.Run(key, func(t *testing.T) {
			r := newApproveRig(t)
			r.set(t, core.PermApprove, core.TalkAll, t0)
			r.restart(t)
			d := r.asks(t, question1, func(p *core.Post) { p.Content = map[string]any{key: "merge"} })
			m := r.slack.Sent()[len(r.slack.Sent())-1]
			if m.Buttons != "" || !strings.Contains(m.Context, "No buttons") {
				t.Fatalf("buttons: %+v", m)
			}
			r.decide(t, d)
			if len(r.answerRows()) != 0 {
				t.Fatal("answered")
			}
			r.said(t, "does not know")
		})
	}
}

func TestApprovalNeeds(t *testing.T) {
	post := func(c map[string]any) core.Post { return core.Post{Content: c} }
	for name, c := range map[string]struct {
		p     core.Post
		needs string
		ok    bool
	}{
		"no content":       {post(nil), "", true},
		"no needs":         {post(map[string]any{"x": 1}), "", true},
		"merge":            {post(map[string]any{"needs": "merge"}), "merge", true},
		"release":          {post(map[string]any{"needs": "release"}), "release", true},
		"delete":           {post(map[string]any{"needs": "delete"}), "delete", true},
		"unknown":          {post(map[string]any{"needs": "approve"}), "", false},
		"a list":           {post(map[string]any{"needs": []any{"merge"}}), "", false},
		"unreadable":       {post(map[string]any{"unreadable": true}), "", false},
		"unreadable false": {post(map[string]any{"unreadable": false}), "", true},
		// a key that only looks like "needs" is never a usual question
		"key Needs":        {post(map[string]any{"Needs": "merge"}), "", false},
		"key NEEDS":        {post(map[string]any{"NEEDS": "merge"}), "", false},
		"key with a space": {post(map[string]any{"needs ": "merge"}), "", false},
		"key with a tab":   {post(map[string]any{"\tneeds": "merge"}), "", false},
		"key long s":       {post(map[string]any{"need\u017f": "merge"}), "", false},
		"both keys":        {post(map[string]any{"needs": "merge", "Needs": "delete"}), "", false},
		"another key":      {post(map[string]any{"needed": "merge", "need": 1}), "", true},
	} {
		needs, ok := core.ApprovalNeeds(c.p)
		if needs != c.needs || ok != c.ok {
			t.Errorf("%s: %q, %v", name, needs, ok)
		}
	}
}

func TestSubPermissionsCountOnlyWithInstruct(t *testing.T) {
	r := newTalkRig(t)
	p := core.Person{Tenant: "ten", Team: "T1", SlackUser: "U1", Member: "dana", ConnectedAt: t0}
	rights := func(t *testing.T) core.Rights {
		t.Helper()
		got, err := core.RightsOf(bg, r.people, "ten", "statefs", p)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	r.set(t, core.PermMerge, core.TalkAll, t0)
	if got := rights(t); got.Gives(core.PermMerge) {
		t.Fatal("Merge counts without Instruct")
	}
	r.set(t, core.PermInstruct, core.TalkAll, t0.Add(time.Hour))
	got := rights(t)
	if !got.Gives(core.PermMerge) || got.Gives(core.PermRelease) {
		t.Fatalf("Merge with Instruct: %+v", got)
	}
	if _, ok := got.Right(core.PermMerge, t0.Add(30*time.Minute)); ok {
		t.Fatal("Merge counts before Instruct")
	}
	if right, ok := got.Right(core.PermMerge, t0.Add(2*time.Hour)); !ok || right != core.RightInstruct {
		t.Fatalf("%q, %v", right, ok)
	}
	// a sub-permission never gives Talk or Approve by itself
	r2 := newTalkRig(t)
	r2.talk(t, core.TalkNobody, t0)
	r2.set(t, core.PermMerge, core.TalkAll, t0)
	only, _ := core.RightsOf(bg, r2.people, "ten", "statefs", p)
	if only.Gives(core.PermTalk) || only.Gives(core.PermApprove) {
		t.Fatalf("Merge alone gives Talk or Approve")
	}
	if core.Parent(core.PermMerge) != core.PermInstruct || core.Parent(core.PermTalk) != "" || !core.IsPermission(core.PermDelete) {
		t.Fatal("Parent or IsPermission")
	}
}

func TestCheckBridgePostNeeds(t *testing.T) {
	decision := func(change func(info map[string]any)) core.Post {
		info := map[string]any{"member": "dana", "decision": "approved", "question": question1, "position": int64(3), "needs": "merge", "decided_at": epoch}
		change(info)
		if needs, _ := info["needs"].(string); actionOf(needs) != nil {
			info["action"] = actionOf(needs)
		}
		return core.Post{Kind: "post.answer", Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP, ReplyTo: question1, Content: map[string]any{"slack": info}}
	}
	for name, c := range map[string]struct {
		post core.Post
		ok   bool
	}{
		"merge":           {decision(func(map[string]any) {}), true},
		"release":         {decision(func(i map[string]any) { i["needs"] = "release" }), true},
		"delete":          {decision(func(i map[string]any) { i["needs"] = "delete" }), true},
		"no needs":        {decision(func(i map[string]any) { delete(i, "needs") }), true},
		"unknown":         {decision(func(i map[string]any) { i["needs"] = "approve" }), false},
		"capital":         {decision(func(i map[string]any) { i["needs"] = "Merge" }), false},
		"empty":           {decision(func(i map[string]any) { i["needs"] = "" }), false},
		"a list":          {decision(func(i map[string]any) { i["needs"] = []any{"merge"} }), false},
		"nil":             {decision(func(i map[string]any) { i["needs"] = nil }), false},
		"a comment":       {core.Post{Kind: "post.comment", Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP, Content: map[string]any{"slack": map[string]any{"member": "dana", "needs": "merge"}}}, false},
		"a post.decision": {core.Post{Kind: "post.decision", Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP, ReplyTo: question1, Content: map[string]any{"slack": map[string]any{"member": "dana", "decision": "approved", "question": question1, "position": int64(3), "question_kind": "post.ask_merge", "needs": "merge"}}}, false},
		"no decision":     {core.Post{Kind: "post.answer", Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP, ReplyTo: question1, Content: map[string]any{"slack": map[string]any{"member": "dana", "needs": "merge", "question": question1}}}, false},
	} {
		if err := core.CheckBridgePost(c.post); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The line of what a question needs is the first thing of the context. Text
// of a client comes after it, cut short, on one line.
func TestTheNeedsLineComesFirstAndNoClientTextPushesItDown(t *testing.T) {
	long := strings.Repeat("x", 2700)
	forged := "ok\nNeeds: nothing · Release"
	q := core.Post{
		EventID: question1, Kind: "post.question", Role: "assistant", Text: "Merge #42?", Session: sessP, Tags: []string{core.TagApprove},
		To: long, Content: map[string]any{"needs": "merge", "stage": forged, "outcome": long},
	}
	m, ok := core.Render(q, core.Link{Channel: "C1"}, nil, core.MarkdownBlockBytes)
	if !ok {
		t.Fatal("not rendered")
	}
	for name, text := range map[string]string{"context": m.Context, "fallback": m.Fallback} {
		if !strings.HasPrefix(text, "Needs: Merge") {
			t.Errorf("%s does not start with the needs: %.80q", name, text)
		}
	}
	if len(m.Context) > 400 || strings.Contains(m.Context, "\n") {
		t.Errorf("the client text is not cut or has lines: %d bytes", len(m.Context))
	}
	// an unknown needs says it first as well
	q.Content = map[string]any{"needs": "deploy", "stage": long}
	m, _ = core.Render(q, core.Link{Channel: "C1"}, nil, core.MarkdownBlockBytes)
	if !strings.HasPrefix(m.Context, "No buttons") || !strings.HasPrefix(m.Fallback, "No buttons") || m.Buttons != "" {
		t.Errorf("%+v", m)
	}
}

// After the decision the message has no buttons, and still says what the
// question needed.
func TestTheMessageAfterTheDecisionStillSaysWhatItNeeded(t *testing.T) {
	r := newApproveRig(t)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	r.set(t, core.PermMerge, core.TalkAll, t0)
	d := r.needsAsk(t, question1, "merge")
	r.decide(t, d)
	if len(r.answerRows()) != 1 {
		t.Fatal("not answered")
	}
	m := r.slack.Updates()[len(r.slack.Updates())-1]
	if m.Buttons != "" || m.Decision == "" || !strings.HasPrefix(m.Context, "Needs: Merge") || !strings.HasPrefix(m.Fallback, "Needs: Merge") {
		t.Fatalf("%+v", m)
	}
}
