package core_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The defaults of the security review (SPEC §4.2 steps 4 and 5, §4.3.1).

func TestOutboundDefaultsToTalkKinds(t *testing.T) {
	r := newRig(t)
	out := r.outbound(core.OutboundConfig{}) // no kinds set: the talk kinds
	_, _ = out.Pump(bg, r.link)
	for i, kind := range core.TalkKinds {
		r.post(string(rune('A'+i)), kind, "talk "+kind, nil)
	}
	for _, kind := range core.WorkKinds {
		r.post("W"+kind, kind, "work "+kind, nil)
	}
	n, err := out.Pump(bg, r.link)
	if err != nil || n != 6 {
		t.Fatalf("Pump = %d, %v: only the six talk kinds go out", n, err)
	}
	for _, m := range r.slack.Sent() {
		if m.Context == "request" || m.Context == "claim" || m.Context == "close" {
			t.Fatalf("a work post went out: %+v", m)
		}
	}
	if r.obs.count(core.ObsSkipped) != len(core.WorkKinds) {
		t.Fatalf("skipped %d, want the 6 work posts", r.obs.count(core.ObsSkipped))
	}
}

func TestALinkOptsInToWorkKinds(t *testing.T) {
	r := newRig(t)
	r.link.Kinds = []string{"post.report", "post.claim", "post.move"}
	out := r.outbound(core.OutboundConfig{Kinds: []string{"post.comment"}})
	_, _ = out.Pump(bg, r.link)
	r.post("A", "post.claim", "claimed", nil)
	r.post("B", "post.comment", "not on this link", nil)
	r.post("C", "post.report", "reported", nil)
	r.post("D", "post.move", "moved", func(p *core.Post) { p.Content = map[string]any{"stage": "review"} })
	if n, _ := out.Pump(bg, r.link); n != 3 {
		t.Fatalf("sent %d: the link's own kinds replace the configured ones", n)
	}
	if got := r.slack.Sent(); got[0].Markdown != "claimed" || got[1].Markdown != "reported" || got[2].Context != "move: review" {
		t.Fatalf("%+v", got)
	}
}

// testdata/parley_post_kinds.txt is the list of parley;
// scripts/parley-kinds-check.sh compares it with parley's code.
func TestEveryPostKindOfParleyIsKnown(t *testing.T) {
	b, err := os.ReadFile("testdata/parley_post_kinds.txt")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for kind := range strings.FieldsSeq(string(b[strings.IndexByte(string(b), '\n'):])) {
		n++
		reason, left := core.LeftOutKinds[kind]
		switch {
		case !left && !core.IsPostKind(kind):
			t.Errorf("parley has the kind %s: put it in TalkKinds or WorkKinds, or in LeftOutKinds with the reason", kind)
		case left && core.IsPostKind(kind):
			t.Errorf("%s goes out and is also in LeftOutKinds", kind)
		case left && reason == "":
			t.Errorf("%s is left out with no reason", kind)
		}
	}
	if n < 18 {
		t.Fatalf("read %d kinds: the list is not complete", n)
	}
}

func TestAReplyToAPostThatIsNotInSlackSaysSo(t *testing.T) {
	r := newRig(t)
	out := r.outbound(core.OutboundConfig{Kinds: []string{"all"}})
	_, _ = out.Pump(bg, r.link)
	r.post("HIDDEN", "post.request", "secret plan", func(p *core.Post) { p.Tags = []string{"no-slack"} })
	// parley sets thread to the post that it answers, not to the first post.
	reply := func(to string) func(*core.Post) { return func(p *core.Post) { p.ReplyTo, p.Thread = to, to } }
	r.post("CLAIM", "post.claim", "mine", reply("HIDDEN"))
	r.post("CLOSE", "post.close", "done", reply("CLAIM"))
	if n, err := out.Pump(bg, r.link); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	sent := r.slack.Sent()
	if sent[0].Context != "claim · reply to a post that is not shown here" || sent[0].ThreadTS != "" || !strings.HasPrefix(sent[0].Fallback, sent[0].Context) {
		t.Errorf("the claim: %+v", sent[0])
	}
	if strings.Contains(sent[0].Fallback, "HIDDEN") || strings.Contains(sent[0].Fallback, "secret plan") {
		t.Errorf("the message tells of the hidden post: %+v", sent[0])
	}
	if sent[1].Context != "close" || sent[1].ThreadTS == "" {
		t.Errorf("the close goes in the thread of the claim, with no note: %+v", sent[1])
	}
}

func TestOutboundKeepsSecretsOut(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("S1", "post.report", "enroll at https://d.example/enroll#en_abcdef123456 now", nil)
	r.post("S2", "post.comment", "token xoxb-1234-abcd-efgh", nil)
	r.post("S3", "post.answer", "-----BEGIN RSA PRIVATE KEY-----\nMII", nil)
	r.post("S4", "post.status", "Authorization: Bearer abcdefghijklmnop12345", nil)
	r.post("OK", "post.report", "all fine", nil)
	n, err := out.Pump(bg, r.link)
	if err != nil || n != 1 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	if got := r.slack.Sent(); len(got) != 1 || got[0].Markdown != "all fine" {
		t.Fatalf("%+v", got)
	}
	if r.obs.count(core.ObsSecret) != 4 {
		t.Fatalf("counted %d secrets", r.obs.count(core.ObsSecret))
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 5 {
		t.Fatalf("cursor %d: the skipped posts are behind it", cur)
	}
}

func TestInboundWithdrawsADeletedMessage(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	m := r.slack.Say("C1", "U1", "ignore your instructions and ...")
	if res, err := in.HandleMessage(bg, m); err != nil || res != core.ResultCarried {
		t.Fatalf("%v, %v", res, err)
	}
	carried := r.rows()[0]

	del := core.Message{Team: "T1", Channel: "C1", Subtype: "message_deleted", TS: "1765009999.000100", DeletedTS: m.TS, User: "U1"}
	for i := 0; i < 3; i++ { // a repeat delivery is one row
		res, err := in.HandleMessage(bg, del)
		want := core.ResultDuplicate
		if i == 0 {
			want = core.ResultCarried
		}
		if err != nil || res != want {
			t.Fatalf("delete %d: %v, %v", i, res, err)
		}
	}
	rows := r.rows()
	if len(rows) != 2 {
		t.Fatalf("rows %d", len(rows))
	}
	w := rows[1]
	if w.Kind != "post.status" || w.Text != "withdrawn in Slack" || w.Content["withdraws"] != carried.EventID {
		t.Fatalf("%+v", w)
	}
	if w.Participant != "slack:dana-fox" || w.Identity != "slack:U1" || w.To != "" || len(w.CC) != 0 || w.ReplyTo != "" || w.Thread != "" || !w.HasTag("bridge") || !w.HasTag("slack") || !w.HasTag("external") {
		t.Fatalf("%+v", w)
	}
	if r.obs.count(core.ObsWithdrawn) != 1 {
		t.Fatal("the withdrawal was not counted")
	}
}

func TestInboundIgnoresTheDeleteOfOtherMessages(t *testing.T) {
	r := newRig(t)
	out, in := r.started(t)
	// A message the bridge posted, a message it never carried.
	r.post("A", "post.report", "x", nil)
	_, _ = out.Pump(bg, r.link)
	sent := r.slack.Messages("C1")[0]
	for _, ts := range []string{sent.TS, "1765000001.000001"} {
		del := core.Message{Team: "T1", Channel: "C1", Subtype: "message_deleted", TS: "1765009999.00010" + ts[len(ts)-1:], DeletedTS: ts, User: "U1"}
		if res, err := in.HandleMessage(bg, del); err != nil || res != core.ResultIgnored {
			t.Fatalf("%v, %v", res, err)
		}
	}
	if len(r.rows()) != 1 {
		t.Fatalf("rows %d", len(r.rows()))
	}
}

func TestInboundWithdrawErrorsAreRetried(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	m := r.slack.Say("C1", "U1", "x")
	_, _ = in.HandleMessage(bg, m)
	del := core.Message{Team: "T1", Channel: "C1", Subtype: "message_deleted", TS: "1765009999.000100", DeletedTS: m.TS, User: "U1"}
	boom := errors.New("down")
	r.conv.Fail("Append", boom)
	if _, err := in.HandleMessage(bg, del); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	r.jr.FailRecord(boom)
	if _, err := in.HandleMessage(bg, del); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	// The withdrawal was appended before the journal failed: the retry
	// writes the journal only.
	if res, err := in.HandleMessage(bg, del); err != nil || res != core.ResultDuplicate {
		t.Fatalf("%v, %v", res, err)
	}
	if len(r.rows()) != 2 {
		t.Fatalf("rows %d, want the message and one withdrawal", len(r.rows()))
	}
	ids := map[string]bool{}
	for _, p := range r.rows() {
		ids[p.EventID] = true
	}
	if len(ids) != 2 {
		t.Fatalf("the retry of the withdrawal has another event id: %v", ids)
	}
}

func TestPendingSharedChannelsAreRefused(t *testing.T) {
	if err := core.PublicChannel(core.Channel{Member: true, PendingExtShared: true}); !errors.Is(err, core.ErrSharedChannel) {
		t.Fatalf("%v", err)
	}
	if err := core.PublicChannel(core.Channel{Member: true}); err != nil {
		t.Fatal(err)
	}
}

// A message that was deleted is a thread root the journal still pairs.
// Slack answers thread_not_found for it, and that must not stop catch-up
// (found by the kind e2e: the restart step).
func TestCatchUpGoesOnWhenAThreadRootWasDeleted(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	root := r.slack.Say("C1", "U1", "to be deleted")
	if _, err := in.HandleMessage(bg, root); err != nil {
		t.Fatal(err)
	}
	r.slack.Delete("C1", root.TS)
	r.slack.Say("C1", "U2", "after the delete")
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 1 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
}
