package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

var bg = context.Background()

func TestOutboundFirstPassStartsAtTheHead(t *testing.T) {
	r := newRig(t)
	r.post("A", "post.report", "old", nil)
	r.post("B", "post.report", "old too", nil)
	out := r.outbound(core.OutboundConfig{})
	n, err := out.Pump(bg, r.link)
	if n != 0 || err != nil || len(r.slack.Sent()) != 0 {
		t.Fatalf("Pump = %d, %v, sent %d", n, err, len(r.slack.Sent()))
	}
	if cur, ok := r.state.OutCursor(r.link); !ok || cur != 2 {
		t.Fatalf("cursor %d %v, want the head, 2", cur, ok)
	}
	if e := r.jr.Entries(); len(e) != 1 || e[0].Type != core.EntryOut || e[0].Position != 2 {
		t.Fatalf("journal %+v", e)
	}
	r.post("C", "post.report", "new", nil)
	if n, _ := out.Pump(bg, r.link); n != 1 {
		t.Fatalf("second Pump sent %d", n)
	}
}

func TestOutboundSendsInOrderAndPairsAndMovesTheCursor(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("E1", "post.report", "one", nil)
	r.post("E2", "post.question", "two", func(p *core.Post) { p.To = "dana"; p.Thread = "E2" })
	r.post("E3", "post.comment", "three", nil)

	n, err := out.Pump(bg, r.link)
	if err != nil || n != 3 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	sent := r.slack.Sent()
	if len(sent) != 3 || sent[0].Markdown != "one" || sent[1].Context != "question → @dana" || sent[2].Markdown != "three" {
		t.Fatalf("sent %+v", sent)
	}
	if sent[0].Username != "reporter (arch)" || sent[0].IconEmoji != ":robot_face:" {
		t.Fatalf("author %+v", sent[0])
	}

	var pairs, last int
	for _, e := range r.jr.Entries() {
		if e.Type == core.EntryPair {
			pairs++
			if e.Dir != core.DirOut || e.Channel != "C1" || e.Conversation != "statefs" || e.TS == "" {
				t.Errorf("pair %+v", e)
			}
		}
		if e.Type == core.EntryOut {
			last = int(e.Position)
		}
	}
	if pairs != 3 || last != 3 {
		t.Fatalf("pairs %d, last cursor %d", pairs, last)
	}
	if _, ts, ok := r.state.Root("E2"); !ok || ts == "" {
		t.Fatal("the state does not hold the pair")
	}
	if n, _ := out.Pump(bg, r.link); n != 0 {
		t.Fatalf("the same posts went again: %d", n)
	}
	if r.obs.count(core.ObsSent) != 3 {
		t.Fatalf("observed %d sent", r.obs.count(core.ObsSent))
	}
}

func TestOutboundPacesOneMessagePerSecondPerChannel(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	for _, id := range []string{"A", "B", "C"} {
		r.post(id, "post.report", id, nil)
	}
	before := len(r.clock.Sleeps())
	if _, err := out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	slept := r.clock.Sleeps()[before:]
	if len(slept) != 2 {
		t.Fatalf("slept %v: want a wait before the 2nd and 3rd message", slept)
	}
	for _, d := range slept {
		if d != time.Second {
			t.Fatalf("waited %v, want 1s (the fake clock does not move between messages)", d)
		}
	}
}

func TestOutboundSkips(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("LOG", "assistant.text", "an agent log", nil)
	r.post("META", "meta.summary", "summary", nil)
	r.post("NO", "post.report", "private", func(p *core.Post) { p.Tags = []string{"no-slack"} })
	r.conv.Seed(r.link.ConversationID, core.Post{EventID: "ECHO", Kind: "post.comment", By: "slack-gateway", Tags: []string{"bridge", "slack", "external"}, Text: "from slack", Position: -1})
	r.conv.Junk(r.link.ConversationID)
	r.post("OK", "post.report", "shown", nil)

	n, err := out.Pump(bg, r.link)
	if err != nil || n != 1 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	if sent := r.slack.Sent(); len(sent) != 1 || sent[0].Markdown != "shown" {
		t.Fatalf("sent %+v", sent)
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 6 {
		t.Fatalf("cursor %d, want 6: skipped rows count", cur)
	}
	if r.obs.count(core.ObsSkipped) != 4 {
		t.Fatalf("skipped %d, want 4", r.obs.count(core.ObsSkipped))
	}
}

func TestOutboundSkippedRowsMoveTheCursorEvenWhenNothingIsSent(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("LOG", "assistant.text", "x", nil)
	if n, err := out.Pump(bg, r.link); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 1 {
		t.Fatalf("cursor %d", cur)
	}
}

func TestOutboundKinds(t *testing.T) {
	r := newRig(t)
	out := r.outbound(core.OutboundConfig{Kinds: []string{"post.report", "post.answer"}})
	_, _ = out.Pump(bg, r.link)
	r.post("A", "post.report", "yes", nil)
	r.post("B", "post.claim", "no", nil)
	r.post("C", "post.answer", "yes", nil)
	if n, _ := out.Pump(bg, r.link); n != 2 {
		t.Fatalf("sent %d", n)
	}
	all := r.outbound(core.OutboundConfig{Kinds: []string{"all"}})
	r.post("D", "post.claim", "now", nil)
	if n, _ := all.Pump(bg, r.link); n != 1 {
		t.Fatalf("all sent %d", n)
	}
}

func TestOutboundWaitsOnA429AndPostsTheSameMessage(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("A", "post.report", "once", nil)
	r.slack.FailPost(&core.RateLimitError{After: 7 * time.Second})
	r.slack.FailPost(&core.RateLimitError{After: 2 * time.Second})
	n, err := out.Pump(bg, r.link)
	if err != nil || n != 1 || len(r.slack.Sent()) != 1 {
		t.Fatalf("Pump = %d, %v, sent %d", n, err, len(r.slack.Sent()))
	}
	got := r.clock.Sleeps()
	if len(got) != 2 || got[0] != 7*time.Second || got[1] != 2*time.Second {
		t.Fatalf("waited %v, want Retry-After 7s then 2s", got)
	}
	if r.obs.count(core.ObsRateLimited) != 2 {
		t.Fatal("the 429s were not observed")
	}
}

func TestOutboundGivesUpAfterManyRateLimits(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("A", "post.report", "x", nil)
	for i := 0; i < 10; i++ {
		r.slack.FailPost(&core.RateLimitError{After: time.Second})
	}
	_, err := out.Pump(bg, r.link)
	if !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 1-1 {
		t.Fatalf("the cursor moved to %d", cur)
	}
}

func TestOutboundRejectedFallsBackToPlainTextThenGoesOn(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("A", "post.report", "fine after the retry", nil)
	r.slack.FailPost(core.ErrRejected)
	n, err := out.Pump(bg, r.link)
	if err != nil || n != 1 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	sent := r.slack.Sent()
	if len(sent) != 1 || sent[0].Markdown != "" || sent[0].Context != "" || !strings.Contains(sent[0].Fallback, "fine after the retry") {
		t.Fatalf("the retry is not plain text: %+v", sent)
	}

	// Rejected twice: log it, count it, go on with the next post.
	r.post("B", "post.report", "dropped", nil)
	r.post("C", "post.report", "next", nil)
	r.slack.FailPost(core.ErrRejected)
	r.slack.FailPost(core.ErrRejected)
	n, err = out.Pump(bg, r.link)
	if err != nil || n != 1 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	if r.obs.count(core.ObsRejected) != 1 {
		t.Fatal("the dropped message was not counted")
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 3 {
		t.Fatalf("cursor %d", cur)
	}
	if _, _, ok := r.state.Root("B"); ok {
		t.Fatal("a dropped message has a pair")
	}
}

func TestOutboundErrorsKeepTheCursorAndBackOff(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("A", "post.report", "one", nil)
	r.post("B", "post.report", "two", nil)
	boom := errors.New("slack is down")
	r.slack.FailPost(boom)

	n, err := out.Pump(bg, r.link)
	if !errors.Is(err, boom) || n != 0 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 0 {
		t.Fatalf("the cursor moved to %d", cur)
	}
	// The caller backs off (core.Backoff) and calls again: nothing is lost.
	var b core.Backoff
	if d := b.Next(); d != time.Second {
		t.Fatal("the first back-off is 1s")
	}
	n, err = out.Pump(bg, r.link)
	if err != nil || n != 2 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	sent := r.slack.Sent()
	if sent[0].Markdown != "one" || sent[1].Markdown != "two" {
		t.Fatalf("order %+v", sent)
	}
}

func TestOutboundErrorAfterSkippedRowsKeepsTheSkips(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("LOG", "assistant.text", "x", nil)
	r.post("A", "post.report", "one", nil)
	r.slack.FailPost(errors.New("down"))
	if _, err := out.Pump(bg, r.link); err == nil {
		t.Fatal("no error")
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 1 {
		t.Fatalf("cursor %d, want 1: the skipped row is behind it", cur)
	}
}

func TestOutboundCursorMovesOnlyAfterTheJournalWrite(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("A", "post.report", "one", nil)
	r.jr.FailRecord(errors.New("disk full"))
	if _, err := out.Pump(bg, r.link); err == nil {
		t.Fatal("no error")
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 0 {
		t.Fatalf("the cursor moved to %d without a journal row", cur)
	}
	// The message is in Slack, so its pair is in memory at once. The next
	// pass writes the journal and does not post again (S1).
	if _, _, ok := r.state.Root("A"); !ok {
		t.Fatal("a sent post is not paired in memory")
	}
	if n, err := out.Pump(bg, r.link); err != nil || n != 0 {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	if len(r.slack.Sent()) != 1 {
		t.Fatalf("sent %d, want 1", len(r.slack.Sent()))
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 1 {
		t.Fatalf("cursor %d after the journal write", cur)
	}
}

func TestOutboundScanAndHeadErrors(t *testing.T) {
	r := newRig(t)
	out := r.outbound(core.OutboundConfig{})
	r.conv.Fail("Head", errors.New("no head"))
	if _, err := out.Pump(bg, r.link); err == nil || !strings.Contains(err.Error(), "head of statefs") {
		t.Fatalf("err = %v", err)
	}
	r.jr.FailRecord(errors.New("disk"))
	if _, err := out.Pump(bg, r.link); err == nil {
		t.Fatal("first pass with a failing journal")
	}
	if _, err := out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	r.conv.Fail("Scan", errors.New("no scan"))
	if _, err := out.Pump(bg, r.link); err == nil || !strings.Contains(err.Error(), "scan statefs") {
		t.Fatalf("err = %v", err)
	}
}

func TestOutboundRowsWrittenBySkippedPostsThenFailingAdvance(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("LOG", "assistant.text", "x", nil)
	r.jr.FailRecord(errors.New("disk"))
	if _, err := out.Pump(bg, r.link); err == nil {
		t.Fatal("advance did not fail")
	}
}

func TestOutboundThreadsFollowTheJournal(t *testing.T) {
	r := newRig(t)
	out, in := r.started(t)
	r.post("ROOT", "post.report", "a report", func(p *core.Post) { p.Thread = "ROOT" })
	if _, err := out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	_, rootTS, _ := r.state.Root("ROOT")

	// A person replies in Slack's thread; then an agent answers that.
	reply := r.slack.Reply("C1", rootTS, "U1", "Does this cover S3?")
	if res, err := in.HandleMessage(bg, reply); err != nil || res != core.ResultCarried {
		t.Fatalf("HandleMessage = %v, %v", res, err)
	}
	rows := r.rows()
	slackPost := rows[len(rows)-1]
	if i := slackInfo(slackPost); slackPost.ReplyTo != "" || slackPost.Thread != "" || i["in_reply_to"] != "ROOT" || i["thread"] != "ROOT" {
		t.Fatalf("the Slack reply: %+v", slackPost)
	}

	r.post("ANS", "post.answer", "yes, S3 is covered", func(p *core.Post) { p.ReplyTo = slackPost.EventID })
	if _, err := out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	sent := r.slack.Sent()
	if got := sent[len(sent)-1]; got.ThreadTS != rootTS || got.Markdown != "yes, S3 is covered" {
		t.Fatalf("the answer went to thread %q: %+v", got.ThreadTS, got)
	}
}
