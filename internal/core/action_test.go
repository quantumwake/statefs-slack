package core_test

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// epoch is the decided_at of a post with no ts_ms.
const epoch = "1970-01-01T00:00:00.000Z"

const head1 = "543b7a1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f50"

// actionOf is a right action for what a question needs, or nil.
func actionOf(needs string) map[string]any {
	return map[string]map[string]any{
		core.PermMerge:   {"kind": "merge", "repo": "quantumwake/statefs", "pr": float64(31), "head": head1},
		core.PermRelease: {"kind": "release", "repo": "quantumwake/statefs", "tag": "v0.7.3", "head": head1},
		core.PermDelete:  {"kind": "delete", "target": "namespace orders"},
	}[needs]
}

// actionContent is the content of a question with that action, or nil.
func actionContent(needs string) map[string]any {
	if a := actionOf(needs); a != nil {
		return map[string]any{"action": a}
	}
	return nil
}

func TestTheActionThatSlackShows(t *testing.T) {
	for needs, want := range map[string]string{
		core.PermMerge:   "*Merge:* <https://github.com/quantumwake/statefs/pull/31|quantumwake/statefs #31> · commit `543b7a1c0d`",
		core.PermRelease: "*Release:* tag `v0.7.3` · <https://github.com/quantumwake/statefs|quantumwake/statefs> · commit `543b7a1c0d`",
		core.PermDelete:  "*Delete:* `namespace orders`",
	} {
		asText, err := json.Marshal(actionOf(needs))
		if err != nil {
			t.Fatal(err)
		}
		for form, action := range map[string]any{"an object": actionOf(needs), "a sealed row": string(asText)} {
			q := core.Post{EventID: question1, Kind: "post.ask_" + needs, Role: "assistant", Text: "May I?", Session: sessP, Content: map[string]any{"action": action}}
			m, ok := core.Render(q, core.Link{Channel: "C1"}, nil, core.MarkdownBlockBytes)
			if !ok || m.Action != want || m.Buttons != question1 || m.NoApprove || !strings.Contains(m.Fallback, want) {
				t.Errorf("%s, %s: %+v", needs, form, m)
			}
		}
	}
	dot := actionOf(core.PermRelease)
	dot["repo"] = "quantumwake/.github"
	if _, why := core.ActionOf(core.Post{Content: map[string]any{"action": dot}}, core.PermRelease); why != "" {
		t.Errorf("a repo that begins with a dot: %s", why)
	}
	// the target is the words of the agent: it stays plain text
	q := core.Post{EventID: question1, Kind: "post.ask_delete", Role: "assistant", Text: "May I?", Session: sessP,
		Content: map[string]any{"action": map[string]any{"kind": "delete", "target": "<https://a.b|ok> <!channel>"}}}
	if m, _ := core.Render(q, core.Link{Channel: "C1"}, nil, core.MarkdownBlockBytes); m.Action != "*Delete:* `&lt;https://a.b|ok&gt; &lt;!channel&gt;`" {
		t.Errorf("%q", m.Action)
	}
}

// A question whose action a person cannot read whole has no Approve, and a
// forged click on Approve answers nothing. It can be refused.
func TestAQuestionWithNoActionCannotBeApproved(t *testing.T) {
	with := func(needs string, change func(map[string]any)) map[string]any {
		a := maps.Clone(actionOf(needs))
		change(a)
		return map[string]any{"action": a}
	}
	set := func(k string, v any) func(map[string]any) { return func(a map[string]any) { a[k] = v } }
	drop := func(k string) func(map[string]any) { return func(a map[string]any) { delete(a, k) } }
	const none, bad = "No action named", "The action cannot be read"
	for name, c := range map[string]struct {
		needs   string
		content map[string]any
		says    string
	}{
		"no content":                 {core.PermMerge, nil, none},
		"no action":                  {core.PermMerge, map[string]any{"text": "x"}, none},
		"null":                       {core.PermMerge, map[string]any{"action": nil}, none},
		"empty text":                 {core.PermMerge, map[string]any{"action": ""}, none},
		"empty object":               {core.PermMerge, map[string]any{"action": map[string]any{}}, none},
		"a list":                     {core.PermMerge, map[string]any{"action": []any{"merge"}}, bad},
		"text that is no JSON":       {core.PermMerge, map[string]any{"action": "merge #31"}, bad},
		"text of a list":             {core.PermMerge, map[string]any{"action": `["merge"]`}, bad},
		"another kind":               {core.PermMerge, actionContent(core.PermDelete), bad},
		"kind in capitals":           {core.PermMerge, with(core.PermMerge, set("kind", "Merge")), bad},
		"no kind":                    {core.PermMerge, with(core.PermMerge, drop("kind")), bad},
		"merge, no repo":             {core.PermMerge, with(core.PermMerge, drop("repo")), bad},
		"merge, no pr":               {core.PermMerge, with(core.PermMerge, drop("pr")), bad},
		"merge, no head":             {core.PermMerge, with(core.PermMerge, drop("head")), bad},
		"merge, a short head":        {core.PermMerge, with(core.PermMerge, set("head", "543b7a1")), bad},
		"merge, pr is text":          {core.PermMerge, with(core.PermMerge, set("pr", "31")), bad},
		"merge, pr is a fraction":    {core.PermMerge, with(core.PermMerge, set("pr", 31.5)), bad},
		"merge, pr is negative":      {core.PermMerge, with(core.PermMerge, set("pr", float64(-31))), bad},
		"repo with markup":           {core.PermMerge, with(core.PermMerge, set("repo", "a/b|c>")), bad},
		"repo is a list":             {core.PermMerge, with(core.PermMerge, set("repo", []any{"a/b"})), bad},
		"a key that is not known":    {core.PermMerge, with(core.PermMerge, set("force", true)), bad},
		"repo is the folder above":   {core.PermMerge, with(core.PermMerge, set("repo", "a/..")), bad},
		"release, no tag":            {core.PermRelease, with(core.PermRelease, drop("tag")), bad},
		"release, no head":           {core.PermRelease, with(core.PermRelease, drop("head")), bad},
		"release, no repo":           {core.PermRelease, with(core.PermRelease, drop("repo")), bad},
		"release, tag with spaces":   {core.PermRelease, with(core.PermRelease, set("tag", "v1 --force")), bad},
		"delete, no target":          {core.PermDelete, with(core.PermDelete, drop("target")), bad},
		"delete, two lines":          {core.PermDelete, with(core.PermDelete, set("target", "a\nb")), bad},
		"delete, a backtick":         {core.PermDelete, with(core.PermDelete, set("target", "a` b")), bad},
		"delete, hidden character":   {core.PermDelete, with(core.PermDelete, set("target", "a\u202eb")), bad},
		"delete, another alphabet":   {core.PermDelete, with(core.PermDelete, set("target", "namespace \u043erders")), bad},
		"delete, a space at the end": {core.PermDelete, with(core.PermDelete, set("target", "orders ")), bad},
		"delete, with a pr":          {core.PermDelete, with(core.PermDelete, set("pr", float64(31))), bad},
		"merge, with a tag":          {core.PermMerge, with(core.PermMerge, set("tag", "v1")), bad},
		"merge, head is null":        {core.PermMerge, with(core.PermMerge, set("head", nil)), bad},
		"delete, too long":           {core.PermDelete, with(core.PermDelete, set("target", strings.Repeat("x", 201))), bad},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApproveRig(t)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, c.needs, core.TalkAll, t0)
			d := r.askKind(t, "post.ask_"+c.needs, c.content)
			sent := r.slack.Sent()
			if m := sent[len(sent)-1]; m.Buttons != question1 || !m.NoApprove || !strings.HasPrefix(m.Action, "*"+c.says+".*") {
				t.Fatalf("in Slack: %+v", m)
			}
			r.decide(t, d)
			r.said(t, c.says)
			if n := len(r.answerRows()); n != 0 {
				t.Fatalf("%d answers", n)
			}
			d.ID, d.Decided = "refuse", core.DecisionRefused
			r.decide(t, d)
			got := r.answerRows()
			if len(got) != 1 || slackInfo(got[0])["decision"] != core.DecisionRefused {
				t.Fatalf("%+v", got)
			}
			if _, has := slackInfo(got[0])["action"]; has {
				t.Error("the decision names an action that the gateway could not read")
			}
		})
	}
}

// Each decision says when the gateway got the click, and which action it is
// for, as the question holds it.
func TestADecisionNamesItsTimeAndItsAction(t *testing.T) {
	for _, decided := range []string{core.DecisionApproved, core.DecisionRefused} {
		for needs := range map[string]bool{core.PermMerge: true, core.PermRelease: true, core.PermDelete: true} {
			r := newApproveRig(t)
			r.set(t, core.PermInstruct, core.TalkAll, t0)
			r.set(t, needs, core.TalkAll, t0)
			d := r.askKind(t, "post.ask_"+needs, actionContent(needs))
			d.Decided = decided
			r.decide(t, d)
			got := r.answerRows()
			if len(got) != 1 {
				t.Fatalf("%s: %d answers", needs, len(got))
			}
			info := slackInfo(got[0])
			if want := d.At.UTC().Format("2006-01-02T15:04:05.000Z"); info["decided_at"] != want || got[0].TSMs != d.At.UnixMilli() {
				t.Errorf("decided_at = %v, ts_ms = %d, want %s", info["decided_at"], got[0].TSMs, want)
			}
			if a, _ := info["action"].(map[string]any); !maps.Equal(a, actionOf(needs)) {
				t.Errorf("%s: the action is %v", needs, info["action"])
			}
		}
	}
	// a usual question has a time and no action
	r := newApproveRig(t)
	r.decide(t, r.asks(t, question1, nil))
	info := slackInfo(r.answerRows()[0])
	if _, has := info["action"]; has || info["decided_at"] == nil || info["reason"] != nil {
		t.Errorf("%+v", info)
	}
}

func TestCheckBridgePostDecision(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 10, 0, 123e6, time.UTC)
	for name, c := range map[string]struct {
		change func(info map[string]any)
		ok     bool
	}{
		"approved":                      {func(map[string]any) {}, true},
		"refused, with a reason":        {func(i map[string]any) { i["decision"], i["reason"] = "refused", "not now" }, true},
		"refused, no action":            {func(i map[string]any) { i["decision"] = "refused"; delete(i, "action") }, true},
		"revoked":                       {func(i map[string]any) { i["decision"] = "revoked" }, true},
		"approved, no action":           {func(i map[string]any) { delete(i, "action") }, false},
		"approved, with a reason":       {func(i map[string]any) { i["reason"] = "x" }, false},
		"refused, an empty reason":      {func(i map[string]any) { i["decision"], i["reason"] = "refused", "" }, false},
		"refused, a reason of no text":  {func(i map[string]any) { i["decision"], i["reason"] = "refused", true }, false},
		"another word":                  {func(i map[string]any) { i["decision"] = "maybe" }, false},
		"no time":                       {func(i map[string]any) { delete(i, "decided_at") }, false},
		"another time":                  {func(i map[string]any) { i["decided_at"] = epoch }, false},
		"an action of another kind":     {func(i map[string]any) { i["action"] = actionOf("delete") }, false},
		"refused, a bad action":         {func(i map[string]any) { i["decision"], i["action"] = "refused", "merge it" }, false},
		"a usual question, with action": {func(i map[string]any) { i["question_kind"] = "post.ask_approval" }, false},
	} {
		info := map[string]any{"member": "dana", "decision": "approved", "decided_at": "2026-12-19T03:10:00.123Z", "question": question1, "position": int64(3), "question_kind": "post.ask_merge", "action": actionOf("merge")}
		c.change(info)
		p := core.Post{Kind: "post.decision", Participant: "slack:dana", Tags: []string{core.TagBridge, core.TagSlack}, To: sessP, ReplyTo: question1, TSMs: at.UnixMilli(), Content: map[string]any{"slack": info}}
		if err := core.CheckBridgePost(p); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A message from before this version has Approve and does not show the action.
// A click on it does not count, and the message then shows the action.
func TestAnApprovalNeedsAMessageThatShowsTheAction(t *testing.T) {
	r := newApproveRig(t)
	r.set(t, core.PermInstruct, core.TalkAll, t0)
	r.set(t, core.PermMerge, core.TalkAll, t0)
	d := r.askKind(t, "post.ask_merge", actionContent(core.PermMerge))
	if d.Shown == "" {
		t.Fatal("the button has no mark")
	}
	old := d
	old.Shown = ""
	r.decide(t, old)
	r.said(t, "It shows it now")
	if m := r.last(t); len(r.answerRows()) != 0 || m.Action == "" || m.Buttons != question1 || m.Shown != d.Shown {
		t.Fatalf("%d answers, %+v", len(r.answerRows()), m)
	}
	r.slack.Fail("Update", errors.New("down"))
	r.decide(t, old)
	r.said(t, "Ask the agent to ask again")
	// a refusal needs no mark, and the new message can be approved
	r.decide(t, d)
	if len(r.answerRows()) != 1 {
		t.Fatal("not approved")
	}
}
