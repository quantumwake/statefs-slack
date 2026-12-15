package statefs

import (
	"slices"
	"testing"

	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// A row that the member moved into a sealed block comes back with each list
// as the text of its JSON (["approve"]), not as a list. Seen in production
// on 2026-12-14: a click on an approval question some minutes old was
// refused, because the tag was read as the one label `["approve"]`.
func TestTagsOfASealedRow(t *testing.T) {
	for name, c := range map[string]struct {
		in   any
		want []string
	}{
		"a list in the WAL":             {[]any{"approve", "x"}, []string{"approve", "x"}},
		"sealed, one tag":               {`["approve"]`, []string{"approve"}},
		"sealed, more tags":             {`["bridge","slack","external"]`, []string{"bridge", "slack", "external"}},
		"sealed, spaces":                {` [ "a" , "b" ] `, []string{"a", "b"}},
		"sealed, a comma in a tag":      {`["a,b","c"]`, []string{"a,b", "c"}},
		"sealed, an empty list":         {`[]`, nil},
		"sealed, not only strings":      {`["a",1,null,"b"]`, []string{"a", "b"}},
		"comma separated, the old form": {"a, b", []string{"a", "b"}},
		"a label that starts with [":    {"[draft", []string{"[draft"}},
		"nothing":                       {nil, nil},
	} {
		if got := labels(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q gave %q, want %q", name, c.in, got, c.want)
		}
	}
}

// What the gateway decides from the tags is the same for a sealed row.
func TestASealedRowIsReadTheSame(t *testing.T) {
	const session = "25fde3bf-8c08-4b6a-957b-23feaf07ee33"
	row := func(kind, tags string) core.Post {
		p, err := decodePost(types.Record{
			"event_id": "01M9SKD6FP6DEC3T9Q6VJ2DYYG", "kind": kind, "session_id": session, "_by": "acme.slack-gateway-acme",
			"tags": tags, "content": `{"text":"May I merge?"}`,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if !core.IsApprovalQuestion(row("post.question", `["approve"]`)) {
		t.Error("a sealed question is not an approval question: a late click is refused")
	}
	if !core.IsOwnRow(row("post.comment", `["bridge","slack","external"]`), "acme.slack-gateway-acme") {
		t.Error("a sealed post of the gateway is not its own: it would go back to Slack")
	}
	if !row("post.comment", `["`+core.TagNoSlack+`"]`).HasTag(core.TagNoSlack) {
		t.Error("a sealed post that must stay out of Slack would go out")
	}
}
