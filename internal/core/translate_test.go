package core_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

func msg(text string) core.Message {
	return core.Message{Team: "T1", Channel: "C1", TS: "1765000000.000100", User: "U1", Text: text, Permalink: "https://x/p1"}
}

func slackInfo(p core.Post) map[string]any { m, _ := p.Content["slack"].(map[string]any); return m }

func TestTranslate(t *testing.T) {
	p := core.Translate(msg("Does this cover S3?"), link, "Dana Fox", pairs{}, 1000)
	if p.Kind != "post.comment" || p.Role != "user" || p.Source != "statefs-slack" {
		t.Fatalf("%+v", p)
	}
	if p.Participant != "slack:dana-fox" || p.Identity != "slack:U1" || p.Text != "Does this cover S3?" || p.Position != -1 {
		t.Fatalf("%+v", p)
	}
	if !reflect.DeepEqual(p.Tags, []string{"bridge", "slack", "external"}) {
		t.Fatalf("tags %v", p.Tags)
	}
	if p.To != "" || len(p.CC) != 0 || p.ReplyTo != "" || p.Thread != "" {
		t.Fatalf("a top-level message has no address and no reply: %+v", p)
	}
	if p.EventID != core.EventID("T1", "C1", "1765000000.000100") || p.TSMs != 1765000000000 {
		t.Fatalf("id %s ts %d", p.EventID, p.TSMs)
	}
	want := map[string]any{"team": "T1", "channel": "C1", "ts": "1765000000.000100", "user": "U1", "name": "dana-fox", "permalink": "https://x/p1"}
	if !reflect.DeepEqual(slackInfo(p), want) {
		t.Fatalf("content %v", p.Content)
	}
	if err := core.CheckBridgePost(p); err != nil {
		t.Fatalf("Translate broke S4: %v", err)
	}
}

// A Slack person shows in statefs by name, as parley shows a speaker:
// participant "slack:<name>", identity "slack:<user id>". The prefix
// keeps the name from equalling a member's handle: a person who calls
// themself "morgan" is "slack:morgan", never "morgan". Two people
// with one name differ in the identity.
func TestTranslateNamesThePersonAndKeepsTheID(t *testing.T) {
	m := msg("x")
	m.User = "U07DANA"
	p := core.Translate(m, link, "morgan", pairs{}, 100)
	if p.Participant != "slack:morgan" || p.Identity != "slack:U07DANA" || slackInfo(p)["name"] != "morgan" {
		t.Fatalf("%+v", p)
	}
	other := m
	other.User = "U99OTHER"
	if q := core.Translate(other, link, "morgan", pairs{}, 100); q.Participant != p.Participant || q.Identity == p.Identity {
		t.Fatalf("two people named morgan must differ in the identity: %q %q", p.Identity, q.Identity)
	}
	// No usable name: the id is the participant, and there is no name key.
	if p := core.Translate(m, link, "!!!", pairs{}, 100); slackInfo(p)["name"] != nil || p.Participant != "slack:U07DANA" {
		t.Errorf("%q %v", p.Participant, slackInfo(p))
	}
	m.User = "@@"
	if p := core.Translate(m, link, "x", pairs{}, 100); p.Participant != "slack:x" || p.Identity != "slack:unknown" {
		t.Errorf("%q %q", p.Participant, p.Identity)
	}
}

func TestTranslateNeverAddresses(t *testing.T) {
	text := "<!here> <!channel> <!everyone> <@U2> <@U3|dana> <!subteam^S1|@docs> please look"
	p := core.Translate(msg(text), link, "x", pairs{}, 1000)
	if p.To != "" || len(p.CC) != 0 || p.ReplyTo != "" || p.Thread != "" {
		t.Fatalf("addressed: %+v", p)
	}
	want := "@here @channel @everyone @slack:U2 @slack:U3 @docs please look"
	if p.Text != want {
		t.Fatalf("text %q, want %q", p.Text, want)
	}
}

func TestFlattenText(t *testing.T) {
	cases := map[string]string{
		"<@U123>":                            "@slack:U123",
		"<#C1|general> and <#C2>":            "#general and #C2",
		"<https://x.test/a>":                 "https://x.test/a",
		"<https://x.test/a|the doc>":         "the doc (https://x.test/a)",
		"<mailto:a@b.c|mail>":                "mail (mailto:a@b.c)",
		"a &lt;b&gt; &amp; c":                "a <b> & c",
		"<!here|here>":                       "@here",
		"<!date^1392734382^{date}|fallback>": "<!date^1392734382^{date}|fallback>",
		"plain":                              "plain",
	}
	for in, want := range cases {
		if got := core.FlattenText(in); got != want {
			t.Errorf("FlattenText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMentions(t *testing.T) {
	text := "<@U1> and <@U2|x> and <@U1> again"
	if got := core.MentionedUsers(text); !reflect.DeepEqual(got, []string{"U1", "U2"}) {
		t.Fatalf("%v", got)
	}
	if got := core.ReplaceMentions(text); got != "@slack:U1 and @slack:U2 and @slack:U1 again" {
		t.Fatalf("%q: a mention is the id, never the display name", got)
	}
}

func TestTranslateThreadsGoInContentNotInReplyTo(t *testing.T) {
	ps := pairs{
		"report": {EventID: "report", Channel: "C1", TS: "1765000000.000050", Thread: "origin", Dir: core.DirOut},
		"born":   {EventID: "born", Channel: "C1", TS: "1765000000.000060", Dir: core.DirIn},
	}
	m := msg("a reply")
	m.ThreadTS = "1765000000.000050"
	p := core.Translate(m, link, "dana", ps, 100)
	if p.ReplyTo != "" || p.Thread != "" {
		t.Fatalf("reply_to %q thread %q: parley would wake the parent's author", p.ReplyTo, p.Thread)
	}
	if i := slackInfo(p); i["in_reply_to"] != "report" || i["thread"] != "origin" {
		t.Fatalf("%v", i)
	}

	m.ThreadTS = "1765000000.000060" // a root with no thread of its own
	if i := slackInfo(core.Translate(m, link, "dana", ps, 100)); i["in_reply_to"] != "born" || i["thread"] != "born" {
		t.Fatalf("%v", i)
	}

	m.ThreadTS = "1765000000.000001" // the root is not paired
	if i := slackInfo(core.Translate(m, link, "dana", ps, 100)); i["in_reply_to"] != nil || i["thread"] != nil {
		t.Fatalf("no pair, nothing named: %v", i)
	}

	m.ThreadTS = m.TS // a thread root itself
	if i := slackInfo(core.Translate(m, link, "dana", ps, 100)); i["in_reply_to"] != nil || core.IsReply(m) {
		t.Fatalf("a root is not a reply: %v", i)
	}
}

func TestWithdrawal(t *testing.T) {
	m := core.Message{Team: "T1", Channel: "C1", TS: "1765000100.000200", DeletedTS: "1765000000.000100", User: "U07DANA"}
	p := core.Withdrawal(m, "01KBS35CG0AVNX2R3DPHEXZE39", "Dana R.")
	if p.Kind != "post.status" || p.Text != "withdrawn in Slack" || p.Content["withdraws"] != "01KBS35CG0AVNX2R3DPHEXZE39" {
		t.Fatalf("%+v", p)
	}
	if p.Participant != "slack:dana-r." || p.Identity != "slack:U07DANA" || !reflect.DeepEqual(p.Tags, []string{"bridge", "slack", "external"}) {
		t.Fatalf("%+v", p)
	}
	if p.To != "" || len(p.CC) != 0 || p.ReplyTo != "" || p.Thread != "" {
		t.Fatalf("addressed: %+v", p)
	}
	if err := core.CheckBridgePost(p); err != nil {
		t.Fatalf("a withdrawal breaks S4: %v", err)
	}
	if p.EventID != core.WithdrawID("T1", "C1", "1765000000.000100", "1765000100.000200") || !core.IsULID(p.EventID) {
		t.Fatalf("id %s", p.EventID)
	}
	if p.EventID == core.EventID("T1", "C1", "1765000000.000100") {
		t.Fatal("the withdrawal has the id of the message")
	}
	m.User = ""
	if got := core.Withdrawal(m, "x", "").Participant; got != "slack:unknown" {
		t.Fatalf("%q", got)
	}
}

func TestCheckBridgePost(t *testing.T) {
	ok := core.Post{Participant: "slack:U1", Tags: []string{"bridge", "slack", "external"}}
	if err := core.CheckBridgePost(ok); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*core.Post){
		"to": func(p *core.Post) { p.To = "x" }, "cc": func(p *core.Post) { p.CC = []string{"x"} },
		"reply_to": func(p *core.Post) { p.ReplyTo = "x" }, "thread": func(p *core.Post) { p.Thread = "x" },
		"participant": func(p *core.Post) { p.Participant = "dana" }, "tags": func(p *core.Post) { p.Tags = []string{"slack"} },
		"slack tag": func(p *core.Post) { p.Tags = []string{"bridge"} },
	} {
		p := ok
		mod(&p)
		if err := core.CheckBridgePost(p); !errors.Is(err, core.ErrBadPost) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLooksSecret(t *testing.T) {
	yes := []string{
		"join: https://directory.statefs.io/enroll#en_abcdef123456", "go to /enroll?token=en_abcdef123456",
		"en_0123456789abcdef0123456789", "the bot token is xoxb-1234-abcd-efgh", "xapp-1-A0B1C2-3456", "xoxp-123-456",
		"-----BEGIN PRIVATE KEY-----\nMIIE", "-----BEGIN OPENSSH PRIVATE KEY-----", "curl -H 'Authorization: Bearer abcdefghijklmnop12345'",
	}
	for _, s := range yes {
		if !core.LooksSecret(s) {
			t.Errorf("%q is not seen as a secret", s)
		}
	}
	no := []string{
		"a report: 3 conversations", "enroll the bridge with statefs-slack enroll", "xoxb is the bot token prefix",
		"the bearer of bad news", "-----BEGIN PUBLIC KEY-----", "token xapp", "Bearer short",
	}
	for _, s := range no {
		if core.LooksSecret(s) {
			t.Errorf("%q is seen as a secret", s)
		}
	}
}

func TestTranslateFiles(t *testing.T) {
	m := msg("see this")
	m.Subtype = "file_share"
	m.Files = []string{"plan.pdf", "shot.png"}
	p := core.Translate(m, link, "dana", pairs{}, 1000)
	want := "see this\n(file not mirrored: `plan.pdf`)\n(file not mirrored: `shot.png`)"
	if p.Text != want {
		t.Fatalf("%q", p.Text)
	}
	m.Text = ""
	p = core.Translate(m, link, "dana", pairs{}, 1000)
	if p.Text != "(file not mirrored: `plan.pdf`)\n(file not mirrored: `shot.png`)" {
		t.Fatalf("%q", p.Text)
	}
}

func TestTranslateCuts(t *testing.T) {
	p := core.Translate(msg(strings.Repeat("é", 100)), link, "dana", pairs{}, 21)
	if !strings.HasPrefix(p.Text, strings.Repeat("é", 10)+"… (cut: ") || !strings.Contains(p.Text, "https://x/p1") {
		t.Fatalf("%q", p.Text)
	}
}
