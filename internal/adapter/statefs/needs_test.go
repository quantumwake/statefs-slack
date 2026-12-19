package statefs

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// A question that needs a permission is read the same from a row in the WAL
// (content is an object) and from a row in a sealed block (content is the text
// of its JSON, and so is each list). The fault of v0.4.1 was a value that came
// in the other form; for needs, a form that cannot be read is never a usual
// approval.
func TestNeedsOfAStoredQuestion(t *testing.T) {
	row := func(content any, tags any) types.Record {
		return types.Record{"event_id": "01J6AAAAAAAAAAAAAAAAAAAA30", "kind": "post.question", "session_id": "25fde3bf-8c08-4b6a-957b-23feaf07ee33", "tags": tags, "content": content}
	}
	for name, c := range map[string]struct {
		rec   types.Record
		needs string
		ok    bool
	}{
		"in the WAL":                  {row(map[string]any{"text": "Merge?", "needs": "merge"}, []any{"approve"}), "merge", true},
		"sealed":                      {row(`{"text":"Merge?","needs":"merge"}`, `["approve"]`), "merge", true},
		"sealed, release":             {row(`{"text":"Release?","needs":"release"}`, `["approve"]`), "release", true},
		"no needs, in the WAL":        {row(map[string]any{"text": "Ok?"}, []any{"approve"}), "", true},
		"no needs, sealed":            {row(`{"text":"Ok?"}`, `["approve"]`), "", true},
		"empty object, sealed":        {row(`{}`, `["approve"]`), "", true},
		"a list, in the WAL":          {row(map[string]any{"text": "x", "needs": []any{"merge"}}, []any{"approve"}), "", false},
		"a list, sealed":              {row(`{"text":"x","needs":["merge"]}`, `["approve"]`), "", false},
		"capital, sealed":             {row(`{"text":"x","needs":"Merge"}`, `["approve"]`), "", false},
		"null, sealed":                {row(`{"text":"x","needs":null}`, `["approve"]`), "", false},
		"a number, sealed":            {row(`{"text":"x","needs":1}`, `["approve"]`), "", false},
		"content that cannot be read": {row(`{"text":"x","needs":"merge"`, `["approve"]`), "", false},
		"content that is a number":    {row(`12`, `["approve"]`), "", false},
		"content of another type":     {row(float64(12), `["approve"]`), "", false},
		"content null":                {row(nil, `["approve"]`), "", true},
	} {
		p, err := decodePost(c.rec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		needs, ok := core.ApprovalNeeds(p)
		if needs != c.needs || ok != c.ok {
			t.Errorf("%s: needs %q, ok %v, want %q, %v (content %v)", name, needs, ok, c.needs, c.ok, p.Content)
		}
	}
}

// A question whose kind says what it needs is read with the same care: bad
// content may have held a needs that says something else.
func TestNeedsOfAStoredAskKind(t *testing.T) {
	for name, c := range map[string]struct {
		content any
		needs   string
		ok      bool
	}{
		"in the WAL":                  {map[string]any{"text": "Merge?"}, "merge", true},
		"sealed":                      {`{"text":"Merge?"}`, "merge", true},
		"content that cannot be read": {`{"text":"x"`, "", false},
		"sealed, another needs":       {`{"text":"x","needs":"delete"}`, "", false},
	} {
		p, err := decodePost(types.Record{"event_id": "01J6AAAAAAAAAAAAAAAAAAAA31", "kind": "post.ask_merge", "session_id": "25fde3bf-8c08-4b6a-957b-23feaf07ee33", "content": c.content})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if needs, ok := core.ApprovalNeeds(p); needs != c.needs || ok != c.ok {
			t.Errorf("%s: needs %q, ok %v", name, needs, ok)
		}
	}
}

// The action of a question (SPEC-0010) is the same from the WAL and from a
// sealed block, also when the block gives the nested object as text.
func TestTheActionOfAStoredQuestion(t *testing.T) {
	const head = "543b7a1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f50"
	const action = `{"kind":"merge","repo":"quantumwake/statefs","pr":31,"head":"` + head + `"}`
	for name, c := range map[string]struct {
		content any
		why     string
	}{
		"in the WAL":                  {map[string]any{"text": "Merge?", "action": map[string]any{"kind": "merge", "repo": "quantumwake/statefs", "pr": json.Number("31"), "head": head}}, ""},
		"sealed":                      {`{"text":"Merge?","action":` + action + `}`, ""},
		"sealed, the action is text":  {`{"text":"Merge?","action":` + strconv.Quote(action) + `}`, ""},
		"sealed, the pr is text":      {`{"text":"Merge?","action":` + strings.Replace(action, "31", `"31"`, 1) + `}`, "The action cannot be read"},
		"sealed, no action":           {`{"text":"Merge?"}`, "No action named"},
		"content that cannot be read": {`{"text":"Merge?","action":` + action, "No action named"},
	} {
		p, err := decodePost(types.Record{"event_id": "01J6AAAAAAAAAAAAAAAAAAAA31", "kind": "post.ask_merge", "session_id": "25fde3bf-8c08-4b6a-957b-23feaf07ee33", "content": c.content})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		a, why := core.ActionOf(p, core.PermMerge)
		if why != c.why || (why == "" && (a.PR != 31 || a.Head != head || a.Repo != "quantumwake/statefs")) {
			t.Errorf("%s: %+v, %q, want %q", name, a, why, c.why)
		}
	}
}

// The journal keeps when an approval ends, and nothing for a decision that
// has no end.
func TestTheJournalKeepsTheEndOfAnApproval(t *testing.T) {
	for _, end := range []int64{0, 1797653400123} {
		e := core.JournalEntry{Type: core.EntryDecision, Conversation: "talk", ConversationID: "ns1", Channel: "C1", EventID: "ev1", TS: "1.2", Dir: core.DecisionApproved, Position: end}
		got, ok := decodeEntry(encodeEntry(e))
		if !ok || got.Position != end || got.Dir != core.DecisionApproved || got.TS != "1.2" {
			t.Errorf("%d: %+v, %v", end, got, ok)
		}
	}
}
