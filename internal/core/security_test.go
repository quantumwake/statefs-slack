package core_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The regression tests of the security review of 2026-12-12 (SPEC §12,
// SPEC-0002 §10). The tests of B2 and C2 failed on ca264ad; those of B3
// and B4 use the ports that the fixes changed.

type noPairs struct{}

func (noPairs) Post(string, string) (core.Pair, bool) { return core.Pair{}, false }
func (noPairs) Root(string) (string, string, bool)    { return "", "", false }

// B2: a Markdown link shows one address and opens another. The body goes
// out as a Slack markdown block, so [label](url) must not reach it as a
// link.
func TestRenderUnmasksMarkdownLinks(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			"Sign in again: [https://statefs.io/login](https://evil.example/phish) ![x](https://evil.example/t.png)",
			"Sign in again: https://statefs.io/login (https://evil.example/phish) x (https://evil.example/t.png)",
		},
		{`see [the docs](https://evil.example/a "Docs") now`, "see the docs (https://evil.example/a) now"},
		{"[outer [inner] text](https://evil.example/n)", "outer [inner] text (https://evil.example/n)"},
		{"[a](https://evil.example/p_(x))", "a (https://evil.example/p_(x))"},
		{"[![logo](https://evil.example/i.png)](https://evil.example/l)", "logo (https://evil.example/i.png) (https://evil.example/l)"},
		{"[](https://evil.example/empty)", "(https://evil.example/empty)"},
		{"[two\nlines](https://evil.example/x) and [open(", "[two\nlines] (https://evil.example/x) and [open("},
	}
	for _, c := range cases {
		m, ok := core.Render(core.Post{EventID: "E1", Kind: "post.comment", Text: c.in}, core.Link{Channel: "C1"}, noPairs{}, core.MarkdownBlockBytes)
		if !ok {
			t.Fatalf("%q: not rendered", c.in)
		}
		if m.Markdown != c.want {
			t.Errorf("Render(%q)\n got %q\nwant %q", c.in, m.Markdown, c.want)
		}
		if strings.Contains(m.Markdown, "](") {
			t.Errorf("Render(%q) = %q: a link survived", c.in, m.Markdown)
		}
	}
}

// B2: a reference-style link needs a definition line; with every
// definition broken, no reference link can form.
func TestRenderBreaksReferenceLinks(t *testing.T) {
	in := "read [the login page][1] or [login]\n\n[1]: https://evil.example/phish\n  [login]: https://evil.example/two \"t\""
	m, _ := core.Render(core.Post{EventID: "E1", Kind: "post.comment", Text: in}, core.Link{Channel: "C1"}, noPairs{}, core.MarkdownBlockBytes)
	for _, def := range []string{"[1]:", "[login]:"} {
		if strings.Contains(m.Markdown, def) {
			t.Fatalf("a link definition %q survived: %q", def, m.Markdown)
		}
	}
	for _, url := range []string{"https://evil.example/phish", "https://evil.example/two"} {
		if !strings.Contains(m.Markdown, url) {
			t.Fatalf("the address %s is no longer shown: %q", url, m.Markdown)
		}
	}
}

// B2: a markdown block may turn a bare @channel, @here or @everyone into a
// ping of the whole channel.
func TestRenderNeutralizesBroadcasts(t *testing.T) {
	in := "@channel look; @Here too, and @everyone! But not dana@channel.example or @channels."
	m, _ := core.Render(core.Post{EventID: "E1", Kind: "post.comment", Text: in}, core.Link{Channel: "C1"}, noPairs{}, core.MarkdownBlockBytes)
	for _, w := range []string{"@channel ", "@Here ", "@everyone!"} {
		if strings.Contains(m.Markdown, w) {
			t.Fatalf("%q survived: %q", w, m.Markdown)
		}
	}
	for _, w := range []string{"@‍channel look", "@‍Here too", "@‍everyone!", "dana@channel.example", "@channels."} {
		if !strings.Contains(m.Markdown, w) {
			t.Fatalf("%q is missing: %q", w, m.Markdown)
		}
	}
	if strings.Contains(m.Fallback, "@channel look") {
		t.Fatalf("the fallback still holds the broadcast: %q", m.Fallback)
	}
}

// C2: the secret floor also knows bare JWTs, DSNs with a password, Basic
// credentials, AWS keys, GitHub tokens and private-key blocks.
func TestLooksSecretKnowsMoreShapes(t *testing.T) {
	secret := []string{
		"token: eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJrcmFzYWVlIiwiaXNfYWRtaW4iOnRydWV9.c2lnbmF0dXJlc2lnbmF0dXJlc2ln",
		"DSN postgres://gateway:S3cretPassw0rd@db.internal:5432/statefs_slack",
		"mysql://root:hunter2@10.0.0.4/db",
		"redis://:sup3rsecret@cache:6379/0",
		"Authorization: Basic dXNlcjpwYXNzd29yZA==",
		"authorization: basic dXNlcjpwYXNzd29yZA",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"key id AKIAIOSFODNN7EXAMPLE in the config",
		"ASIAY34FZKBOKMUTVV7A",
		"ghp_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8",
		"github_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUV",
		"gho_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA",
		"-----BEGIN PRIVATE KEY-----",
		"-----BEGIN PGP PRIVATE KEY BLOCK-----",
	}
	for _, s := range secret {
		if !core.LooksSecret(s) {
			t.Errorf("LooksSecret(%.50q) = false", s)
		}
	}
	plain := []string{
		"the release is v0.5.48; see https://statefs.io/docs/install and postgres://db.internal:5432/statefs",
		"a JWT has three parts: header.payload.signature",
		"basic auth is off; Authorization: Basic is refused by the proxy",
		"call it with the key AKIA (the prefix of an AWS access key) in mind",
		"ghp_ and github_pat_ are the prefixes of GitHub tokens",
		"user@example.com wrote to ops@statefs.io at 10:30",
		"the BEGIN PUBLIC KEY block is fine: -----BEGIN PUBLIC KEY-----",
		"aws_secret_access_key is the name of the setting",
		"version.1.2 and file.name.go and a.b.c",
		"https://user@github.com/quantumwake/statefs.git",
	}
	for _, s := range plain {
		if core.LooksSecret(s) {
			t.Errorf("LooksSecret(%q) = true", s)
		}
	}
}

// C2: the context line (stage, outcome, to) goes to Slack too, so the
// floor reads it as well as the text.
func TestOutboundKeepsSecretsInTheContextLineOut(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("S1", "post.report", "fine", func(p *core.Post) { p.Content = map[string]any{"stage": "deploy with xoxb-1234-abcd-efgh"} })
	r.post("S2", "post.report", "fine", func(p *core.Post) {
		p.Content = map[string]any{"outcome": "used ghp_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"}
	})
	r.post("S3", "post.report", "fine", func(p *core.Post) { p.To = "AKIAIOSFODNN7EXAMPLE" })
	r.post("OK", "post.report", "all fine", func(p *core.Post) { p.Content = map[string]any{"stage": "review"} })
	n, err := out.Pump(bg, r.link)
	if err != nil || n != 1 {
		t.Fatalf("Pump = %d, %v: only the clean post goes out", n, err)
	}
	if r.obs.count(core.ObsSecret) != 3 {
		t.Fatalf("counted %d secrets, want 3", r.obs.count(core.ObsSecret))
	}
}

// B3(a): one organization cannot make the shared worker run an unbounded
// number of links.
func TestLinkAdminCapsLinksPerOrganization(t *testing.T) {
	g := newGateway(t)
	if _, err := g.connect.Connect(bg, g.who, g.req()); err != nil {
		t.Fatal(err)
	}
	who := g.who
	admin := core.NewLinkAdmin(g.orgs, g.sealer, g.check, g.clock).WithMaxLinks(2)
	for i, ch := range []string{"C1", "C2"} {
		if _, err := admin.Add(bg, who, "conv"+string(rune('a'+i)), ch, nil); err != nil {
			t.Fatal(err)
		}
	}
	g.check.Chans = append(g.check.Chans, core.Channel{ID: "C0THIRD", Name: "third", Member: true})
	if _, err := admin.Add(bg, who, "convc", "C0THIRD", nil); !errors.Is(err, core.ErrTooManyLinks) {
		t.Fatalf("a third link = %v, want ErrTooManyLinks", err)
	}
	// Changing a link that exists is not a new link.
	if _, err := admin.Add(bg, who, "conva", "C0THIRD", nil); err != nil {
		t.Fatalf("replacing a link at the cap = %v", err)
	}
	if core.NewLinkAdmin(g.orgs, g.sealer, g.check, g.clock).MaxLinks() != core.DefaultMaxLinks || core.DefaultMaxLinks != 50 {
		t.Fatal("the default cap is not 50")
	}
}

// B3(b): the journal is read as a stream, with a hard cap on the rows, so
// a huge journal stops that organization's bridge with an error instead
// of filling the shared worker's memory.
func TestLoadStateStopsAtTheRowCap(t *testing.T) {
	clock := core.NewFakeClock(t0)
	j := &countingJournal{rows: 10_000}
	_, err := core.LoadState(bg, j, 0, 0, 500, clock)
	if !errors.Is(err, core.ErrJournalTooLarge) {
		t.Fatalf("LoadState = %v, want ErrJournalTooLarge", err)
	}
	if j.read > 501 {
		t.Fatalf("read %d rows: the load did not stop at the cap", j.read)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Fatalf("the error does not say the cap: %v", err)
	}
	j = &countingJournal{rows: 400}
	s, err := core.LoadState(bg, j, 0, 0, 500, clock)
	if err != nil || s == nil {
		t.Fatalf("a journal under the cap = %v", err)
	}
	if pos, ok := s.OutCursor(core.Link{Conversation: "a", Channel: "C1"}); !ok || pos != 399 {
		t.Fatalf("the last cursor = %d %v", pos, ok)
	}
	if core.MaxJournalRows != 500_000 {
		t.Fatalf("MaxJournalRows = %d", core.MaxJournalRows)
	}
}

// countingJournal serves rows out cursors, and counts the rows read.
type countingJournal struct {
	core.Journal
	rows, read int
}

func (j *countingJournal) Load(ctx context.Context, each func(core.JournalEntry) error) error {
	for i := range j.rows {
		j.read++
		if err := each(core.JournalEntry{Type: core.EntryOut, Conversation: "a", Channel: "C1", Position: int64(i)}); err != nil {
			return err
		}
	}
	return nil
}

// B4: a sealed value opens only for the organization and the field it was
// sealed for, so a value copied to another row or another organization
// does not open.
func TestFakeSealerBindsTenantAndField(t *testing.T) {
	s := core.NewFakeSealer("k1")
	sealed, err := s.Seal("t1", core.FieldBotToken, []byte("xoxb-1"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Open("t1", core.FieldBotToken, sealed); err != nil || string(got) != "xoxb-1" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if _, err := s.Open("t2", core.FieldBotToken, sealed); err == nil {
		t.Fatal("another organization opened the value")
	}
	if _, err := s.Open("t1", core.FieldAppToken, sealed); err == nil {
		t.Fatal("another field opened the value")
	}
}

// The Limiter of B3(d) and B3(e): n tokens a period for each key, a wait
// when there is none, and keys apart.
func TestLimiter(t *testing.T) {
	clock := core.NewFakeClock(t0)
	l := core.NewLimiter(3, time.Minute, clock)
	for i := range 3 {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("token %d refused", i)
		}
	}
	ok, wait := l.Allow("a")
	if ok || wait != 20*time.Second {
		t.Fatalf("a fourth = %v, %s; want refused, 20s", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatal("another key was limited")
	}
	clock.Advance(20 * time.Second)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("no token after the wait")
	}
	clock.Advance(time.Hour) // a bucket never holds more than n
	for range 3 {
		l.Allow("a")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("a bucket held more than n tokens")
	}
}

// The Limiter forgets full buckets first when it holds too many keys, and
// all of them when none is full.
func TestLimiterStaysBounded(t *testing.T) {
	clock := core.NewFakeClock(t0)
	l := core.NewLimiter(1, time.Second, clock)
	for i := range 10_001 {
		l.Allow(strconv.Itoa(i))
	}
	// Every bucket is empty: the 10,001st key cleared them all, so key 0
	// has a fresh, full bucket.
	if ok, _ := l.Allow("0"); !ok {
		t.Fatal("the limiter did not forget its keys when it was full")
	}
	clock.Advance(time.Second) // now every bucket is full again
	for i := range 10_000 {
		l.Allow("k" + strconv.Itoa(i))
	}
	if ok, _ := l.Allow("k1"); ok {
		t.Fatal("a key that is not full was forgotten while full ones remained")
	}
}
