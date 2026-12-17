package core_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/quantumwake/statefs-slack/internal/core"
)

var link = core.Link{Conversation: "statefs", ConversationID: "conv-001", Channel: "C1"}

// pairs is a PairLookup of fixed pairs.
type pairs map[string]core.Pair

func (p pairs) Root(eventID string) (string, string, bool) {
	x, ok := p[eventID]
	if !ok {
		return "", "", false
	}
	if x.ThreadTS != "" {
		return x.Channel, x.ThreadTS, true
	}
	return x.Channel, x.TS, true
}

func (p pairs) Post(channel, ts string) (core.Pair, bool) {
	for _, x := range p {
		if x.Channel == channel && x.TS == ts {
			return x, true
		}
	}
	return core.Pair{}, false
}

func TestRenderEachKind(t *testing.T) {
	kinds := map[string]string{
		"post.question": "question", "post.answer": "answer", "post.comment": "comment",
		"post.report": "report", "post.artifact": "artifact", "post.status": "status",
		"post.request": "request", "post.claim": "claim", "post.close": "close", "post.move": "move",
		"post.objective": "objective", "post.assessment": "assessment",
	}
	for kind, label := range kinds {
		m, ok := core.Render(core.Post{EventID: "E1", Kind: kind, Participant: "reporter", Text: "hello"}, link, pairs{}, 100)
		if !ok {
			t.Fatalf("%s did not render", kind)
		}
		if m.Context != label || m.Markdown != "hello" || m.Username != "reporter" || m.Channel != "C1" {
			t.Errorf("%s: %+v", kind, m)
		}
		if m.Fallback != label+"\nhello" || m.ThreadTS != "" {
			t.Errorf("%s fallback %q thread %q", kind, m.Fallback, m.ThreadTS)
		}
	}
}

func TestRenderLeavesOutWhatIsNotAPost(t *testing.T) {
	for _, kind := range []string{"user.message", "assistant.text", "tool.use", "session.start", "meta.purpose", "agent.started", "persona.version", ""} {
		if _, ok := core.Render(core.Post{Kind: kind, Text: "x"}, link, pairs{}, 100); ok {
			t.Errorf("%q rendered", kind)
		}
		if core.IsPostKind(kind) {
			t.Errorf("%q is a post kind", kind)
		}
	}
	if _, ok := core.Render(core.Post{Kind: "post.report", Tags: []string{"nightly", "no-slack"}, Text: "x"}, link, pairs{}, 100); ok {
		t.Error("no-slack rendered")
	}
}

func TestRenderContextLine(t *testing.T) {
	cases := []struct {
		p    core.Post
		want string
	}{
		{core.Post{Kind: "post.question", To: "dana"}, "question → @dana"},
		{core.Post{Kind: "post.request", To: "*"}, "request → @everyone"},
		{core.Post{Kind: "post.close", Content: map[string]any{"outcome": "resolved"}}, "close: resolved"},
		{core.Post{Kind: "post.status", Content: map[string]any{"stage": "review", "outcome": "ok"}, To: "x"}, "status: review: ok → @x"},
		{core.Post{Kind: "post.close", Content: map[string]any{"outcome": 3}}, "close"},
		{core.Post{Kind: "post.move", Content: map[string]any{"stage": "review"}}, "move: review"},
	}
	for _, c := range cases {
		c.p.Text = "t"
		m, _ := core.Render(c.p, link, pairs{}, 100)
		if m.Context != c.want {
			t.Errorf("context %q, want %q", m.Context, c.want)
		}
	}
}

func TestRenderNamesAndIcons(t *testing.T) {
	m, _ := core.Render(core.Post{Kind: "post.report", Identity: "alice", Text: "x"}, link, pairs{}, 100)
	if m.Username != "alice" || m.IconEmoji != ":bust_in_silhouette:" {
		t.Errorf("%+v", m)
	}
	m, _ = core.Render(core.Post{Kind: "post.report", Role: "assistant", Participant: "bot", Identity: "alice", Text: "x"}, link, pairs{}, 100)
	if m.Username != "bot (alice)" || m.IconEmoji != ":robot_face:" {
		t.Errorf("%+v", m)
	}
	m, _ = core.Render(core.Post{Kind: "post.report", Text: "x"}, link, pairs{}, 100)
	if m.Username != "statefs" {
		t.Errorf("%+v", m)
	}
}

func TestRenderEmptyBody(t *testing.T) {
	m, _ := core.Render(core.Post{Kind: "post.claim", Text: "  \n"}, link, pairs{}, 100)
	if m.Markdown != "_(no text)_" {
		t.Errorf("%q", m.Markdown)
	}
}

func TestRenderCutsOnARuneBoundary(t *testing.T) {
	body := strings.Repeat("é", 100) // 2 bytes each
	m, _ := core.Render(core.Post{EventID: "01ABC", Kind: "post.report", Text: body}, link, pairs{}, 11)
	if !utf8.ValidString(m.Markdown) {
		t.Fatal("the cut split a rune")
	}
	if !strings.HasPrefix(m.Markdown, strings.Repeat("é", 5)+"… (cut: ") || !strings.Contains(m.Markdown, "event `01ABC`)") {
		t.Fatalf("cut text %q", m.Markdown)
	}
	if strings.Contains(m.Markdown, "éé…") && strings.Count(m.Markdown, "é") != 5 {
		t.Fatalf("too much kept: %q", m.Markdown)
	}

	big := strings.Repeat("x", 5000)
	m, _ = core.Render(core.Post{EventID: "E", Kind: "post.report", Text: big}, link, pairs{}, core.MarkdownBlockBytes)
	if len(m.Markdown) != 5000 {
		t.Fatal("a body under the limit was cut")
	}
	if len(m.Fallback) > core.FallbackBytes+100 || !strings.Contains(m.Fallback, "cut:") {
		t.Fatalf("fallback is %d bytes", len(m.Fallback))
	}
}

func TestRenderThreads(t *testing.T) {
	ps := pairs{
		"root":  {EventID: "root", Channel: "C1", TS: "10.000001"},
		"reply": {EventID: "reply", Channel: "C1", TS: "11.000001", ThreadTS: "10.000001"},
		"other": {EventID: "other", Channel: "C2", TS: "12.000001"},
	}
	cases := []struct {
		name string
		p    core.Post
		want string
	}{
		{"reply_to a root", core.Post{EventID: "n", ReplyTo: "root"}, "10.000001"},
		{"reply_to a reply goes to its root", core.Post{EventID: "n", ReplyTo: "reply"}, "10.000001"},
		{"thread only", core.Post{EventID: "n", Thread: "root"}, "10.000001"},
		{"reply_to wins over thread", core.Post{EventID: "n", ReplyTo: "reply", Thread: "other"}, "10.000001"},
		{"thread when reply_to is unpaired", core.Post{EventID: "n", ReplyTo: "unknown", Thread: "root"}, "10.000001"},
		{"no pair", core.Post{EventID: "n", ReplyTo: "unknown", Thread: "unknown"}, ""},
		{"a pair in another channel", core.Post{EventID: "n", ReplyTo: "other"}, ""},
		{"its own thread", core.Post{EventID: "n", Thread: "n"}, ""},
		{"a reply to itself", core.Post{EventID: "n", ReplyTo: "n"}, ""},
		{"none", core.Post{EventID: "n"}, ""},
	}
	for _, c := range cases {
		c.p.Kind, c.p.Text = "post.comment", "t"
		m, _ := core.Render(c.p, link, ps, 100)
		if m.ThreadTS != c.want {
			t.Errorf("%s: thread %q, want %q", c.name, m.ThreadTS, c.want)
		}
		note := c.want == "" && c.p.ReplyTo != "" && c.p.ReplyTo != c.p.EventID
		if got := strings.Contains(m.Context, "reply to an earlier post"); got != note {
			t.Errorf("%s: the context is %q, want the note: %v", c.name, m.Context, note)
		}
	}
}

func TestIsOwnRow(t *testing.T) {
	cases := []struct {
		name string
		p    core.Post
		want bool
	}{
		{"stamped by the bridge", core.Post{By: "slack-gateway", Tags: []string{"bridge", "slack"}}, true},
		{"stamped by the bridge, no slack tag", core.Post{By: "slack-gateway"}, false},
		{"another writer with the tag", core.Post{By: "dana", Tags: []string{"slack"}}, false},
		{"no stamp, the bridge's source", core.Post{Source: "statefs-slack", Tags: []string{"slack"}}, true},
		{"no stamp, another source", core.Post{Source: "claude-code", Tags: []string{"slack"}}, false},
		{"no identity known", core.Post{By: "x", Tags: []string{"slack"}}, false},
	}
	for _, c := range cases {
		id := "slack-gateway"
		if c.name == "no identity known" {
			id = ""
		}
		if got := core.IsOwnRow(c.p, id); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEventIDIsStableAndAULID(t *testing.T) {
	a := core.EventID("T1", "C1", "1765000000.000100")
	if a != core.EventID("T1", "C1", "1765000000.000100") {
		t.Fatal("not stable")
	}
	if !core.IsULID(a) {
		t.Fatalf("%q is not a ULID", a)
	}
	for _, other := range []string{core.EventID("T2", "C1", "1765000000.000100"), core.EventID("T1", "C2", "1765000000.000100"), core.EventID("T1", "C1", "1765000000.000200")} {
		if other == a {
			t.Fatal("two messages share an id")
		}
	}
	// The time part is the ts in milliseconds: ids sort by time.
	early := core.EventID("T1", "C1", "1765000000.000000")
	late := core.EventID("T1", "C1", "1765000001.000000")
	if early[:10] >= late[:10] {
		t.Fatalf("time part %q !< %q", early[:10], late[:10])
	}
	// 1765000000000 ms in Crockford base 32 is 01KC6Q... check by decoding.
	if got := decodeTime(a); got != 1765000000000 {
		t.Fatalf("the time part is %d ms", got)
	}
}

func decodeTime(id string) int64 {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	var n int64
	for _, r := range id[:10] {
		n = n<<5 | int64(strings.IndexRune(alphabet, r))
	}
	return n
}

func TestIsULID(t *testing.T) {
	for _, s := range []string{"", "short", "01J6AAAAAAAAAAAAAAAAAAAA12", strings.Repeat("0", 26)} {
		want := len(s) == 26
		if core.IsULID(s) != want {
			t.Errorf("IsULID(%q)", s)
		}
	}
	for _, s := range []string{"81J6AAAAAAAAAAAAAAAAAAAA12", "01J6AAAAAAAAAAAAAAAAAAAAIL", "01J6AAAAAAAAAAAAAAAAAAAAU1"} {
		if core.IsULID(s) {
			t.Errorf("IsULID(%q) is true", s)
		}
	}
}

func TestTimestamps(t *testing.T) {
	if core.TSMs("1765000000.000100") != 1765000000000 || core.TSMs("1765000000.123456") != 1765000000123 {
		t.Fatal("TSMs")
	}
	if core.TSMs("1765000000") != 1765000000000 || core.TSMs("1765000000.5") != 1765000000500 {
		t.Fatal("TSMs with a short fraction")
	}
	for _, bad := range []string{"", "x", "-1.0", "1.x", "1.-5"} {
		if core.TSMs(bad) != 0 || !core.TSTime(bad).IsZero() {
			t.Errorf("%q is not a ts", bad)
		}
	}
	ts := core.TSOf(time.Unix(1765000000, 42_000))
	if ts != "1765000000.000042" {
		t.Fatalf("TSOf = %q", ts)
	}
	if core.TSTime(ts).Unix() != 1765000000 {
		t.Fatal("TSTime")
	}
	if !core.TSAfter("2.0", "1.9") || core.TSAfter("1.9", "2.0") || !core.TSAfter("1.000002", "1.000001") || core.TSAfter("1.000001", "1.000001") {
		t.Fatal("TSAfter")
	}
	if core.TSAfter("x", "1.0") || !core.TSAfter("1.0", "x") {
		t.Fatal("TSAfter with a value that is not a ts")
	}
}

func TestCleanHandle(t *testing.T) {
	cases := map[string]string{
		"Dana Fox":                     "dana-fox",
		"dana":                         "dana",
		"  --Dana__Fox.Jr--  ":         "dana__fox.jr",
		"Zoë Ünal":                     "zo-nal",
		"U12345":                       "u12345",
		"@@@":                          "",
		"":                             "",
		"a b   c":                      "a-b-c",
		strings.Repeat("a", 60):        strings.Repeat("a", 40),
		strings.Repeat("a", 39) + " b": strings.Repeat("a", 39),
	}
	for in, want := range cases {
		if got := core.CleanHandle(in); got != want {
			t.Errorf("CleanHandle(%q) = %q, want %q", in, got, want)
		}
	}
}

// A post cannot command the channel: Slack's markup (<!channel>, <@U…>,
// <url|text>) and & are escaped in every text the message carries, and
// the name always says it comes from statefs.
func TestRenderEscapesSlackMarkup(t *testing.T) {
	l := core.Link{Conversation: "c", ConversationID: "id", Channel: "C1"}
	p := core.Post{EventID: "01J00000000000000000000000", Kind: "post.comment", Participant: "Slackbot<@U1>",
		Text: "hi <!channel> see <https://evil.example|Docs> & <@U123>", To: "<!here>"}
	m, ok := core.Render(p, l, pairs{}, 11000)
	if !ok {
		t.Fatal("not rendered")
	}
	for name, text := range map[string]string{"markdown": m.Markdown, "fallback": m.Fallback, "context": m.Context} {
		if strings.ContainsAny(text, "<>") {
			t.Errorf("%s keeps Slack markup: %q", name, text)
		}
	}
	if !strings.Contains(m.Markdown, "&lt;!channel&gt;") || !strings.Contains(m.Markdown, "&amp;") {
		t.Errorf("markdown not escaped: %q", m.Markdown)
	}
	if m.Username != "SlackbotU1" {
		t.Errorf("username %q: the markup must be gone", m.Username)
	}
	if got := core.EscapeSlack("a<b>&c"); got != "a&lt;b&gt;&amp;c" {
		t.Errorf("EscapeSlack: %q", got)
	}
	// A cut never leaves half an entity.
	long := core.Post{EventID: "01J00000000000000000000000", Kind: "post.comment", Participant: "x", Text: strings.Repeat("<", 100)}
	m, _ = core.Render(long, l, pairs{}, 42)
	if i := strings.LastIndex(m.Markdown, "…"); i < 0 || strings.Contains(m.Markdown[:i], "&l…") || strings.HasSuffix(m.Markdown[:i], "&") || strings.HasSuffix(m.Markdown[:i], "&lt") {
		t.Errorf("cut inside an entity: %q", m.Markdown)
	}
	// A name with nothing left is "statefs".
	m, _ = core.Render(core.Post{EventID: "01J00000000000000000000000", Kind: "post.comment", Participant: "<<>>"}, l, pairs{}, 100)
	if m.Username != "statefs" {
		t.Errorf("empty name: %q", m.Username)
	}
}

// Slack shows the author as parley does (speakerOf): "participant
// (identity#session8)". The bridge's own identity never shows.
func TestRenderShowsTheSpeakerAsParleyDoes(t *testing.T) {
	cases := []struct {
		p    core.Post
		want string
	}{
		{core.Post{Participant: "tester", Identity: "alice-laptop", Session: "01a26b37-aaaa-bbbb"}, "tester (alice-laptop#01a26b37)"},
		{core.Post{Participant: "tester", Identity: "alice-laptop"}, "tester (alice-laptop)"},
		{core.Post{Participant: "tester", By: "alice-laptop", Session: "01a26b37"}, "tester (alice-laptop#01a26b37)"},
		{core.Post{Participant: "tester"}, "tester"},
		{core.Post{Identity: "alice", Session: "abc"}, "alice#abc"},
		{core.Post{}, "statefs"},
	}
	for _, c := range cases {
		c.p.EventID, c.p.Kind, c.p.Text = "E1", "post.comment", "x"
		m, _ := core.Render(c.p, link, pairs{}, 100)
		if m.Username != c.want {
			t.Errorf("%+v: username %q, want %q", c.p, m.Username, c.want)
		}
		if strings.Contains(m.Username, "slack-gateway") || strings.Contains(m.Username, "(statefs)") {
			t.Errorf("the bridge's name shows: %q", m.Username)
		}
	}
}
