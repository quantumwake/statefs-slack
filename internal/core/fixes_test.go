package core_test

// Regression tests for the review of PR #2 (findings 1 to 4). Each one
// failed on d210de1.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// countingSlack counts the catch-up calls, and answers 429 once more
// than perMinute calls of either kind were made in a minute of the fake
// clock (perMinute 0: no limit).
type countingSlack struct {
	*core.FakeSlack
	clock     core.Clock
	perMinute int

	mu      sync.Mutex
	recent  []time.Time
	history int
	replies int
	limited int
	oldest  []string // the after of each Replies call
}

func (s *countingSlack) limit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.perMinute == 0 {
		return nil
	}
	now := s.clock.Now()
	keep := s.recent[:0]
	for _, c := range s.recent {
		if now.Sub(c) < time.Minute {
			keep = append(keep, c)
		}
	}
	s.recent = keep
	if len(s.recent) >= s.perMinute {
		s.limited++
		return &core.RateLimitError{After: 30 * time.Second}
	}
	s.recent = append(s.recent, now)
	return nil
}

func (s *countingSlack) History(ctx context.Context, channel, after string, max int) ([]core.Message, error) {
	s.mu.Lock()
	s.history++
	s.mu.Unlock()
	if err := s.limit(); err != nil {
		return nil, err
	}
	return s.FakeSlack.History(ctx, channel, after, max)
}

func (s *countingSlack) Replies(ctx context.Context, channel, threadTS, after string, max int) ([]core.Message, error) {
	s.mu.Lock()
	s.replies++
	s.oldest = append(s.oldest, after)
	s.mu.Unlock()
	if err := s.limit(); err != nil {
		return nil, err
	}
	return s.FakeSlack.Replies(ctx, channel, threadTS, after, max)
}

func (s *countingSlack) counts() (history, replies int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.history, s.replies
}

// sentRoots pumps n posts out, so the journal pairs n top-level Slack
// messages of the bridge's own: the threads catch-up may read.
func sentRoots(t *testing.T, r *rig, out *core.Outbound, n int) []string {
	t.Helper()
	for i := 0; i < n; i++ {
		r.post(fmt.Sprintf("01JA0000000000000000000%03d", i), "post.report", "x", nil)
	}
	for {
		k, err := out.Pump(bg, r.link)
		if err != nil {
			t.Fatal(err)
		}
		if k == 0 {
			break
		}
	}
	var roots []string
	for i := 0; i < n; i++ {
		_, ts, ok := r.state.Root(fmt.Sprintf("01JA0000000000000000000%03d", i))
		if !ok {
			t.Fatalf("post %d has no pair", i)
		}
		roots = append(roots, ts)
	}
	return roots
}

// Finding 1: catch-up asks conversations.replies only for a thread that
// has replies it has not read, and only from the last reply it read.
func TestCatchUpReadsRepliesOnlyOfThreadsWithNewReplies(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	roots := sentRoots(t, r, out, 60)
	cs := &countingSlack{FakeSlack: r.slack, clock: r.clock}
	in := core.NewInbound(core.InboundConfig{State: r.state}, r.conv, cs, r.jr, r.clock)
	in.Attach(r.link)
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if _, replies := cs.counts(); replies != 0 {
		t.Fatalf("60 threads without replies cost %d conversations.replies calls, want 0", replies)
	}

	// A reply in an old thread is found by a thread sweep: one an hour.
	first := r.slack.Reply("C1", roots[7], "U1", "a reply")
	r.clock.Advance(time.Hour)
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 1 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	if _, replies := cs.counts(); replies != 1 {
		t.Fatalf("one thread with a reply cost %d replies calls, want 1", replies)
	}
	r.clock.Advance(time.Hour)
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 0 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	if _, replies := cs.counts(); replies != 1 {
		t.Fatalf("a thread with nothing new was read again: %d replies calls", replies)
	}
	r.slack.Reply("C1", roots[7], "U2", "another")
	r.clock.Advance(time.Hour)
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 1 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	cs.mu.Lock()
	last := cs.oldest[len(cs.oldest)-1]
	cs.mu.Unlock()
	if last != first.TS {
		t.Fatalf("replies read from %q, want from the last reply read %q", last, first.TS)
	}
	if len(r.rows()) != 62 {
		t.Fatalf("rows %d, want 60 reports and 2 replies", len(r.rows()))
	}
}

// Finding 1: under Slack's rate limit, catch-up waits for Retry-After and
// goes on at the same call; it finishes, and carries every reply.
func TestCatchUpFinishesUnderSlackRateLimit(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	roots := sentRoots(t, r, out, 60)
	for _, root := range roots {
		r.slack.Reply("C1", root, "U1", "reply")
		r.clock.Advance(10 * time.Second) // under the per-user limit
	}
	cs := &countingSlack{FakeSlack: r.slack, clock: r.clock, perMinute: 50}
	in := core.NewInbound(core.InboundConfig{State: r.state, PerUserPerMinute: 1000}, r.conv, cs, r.jr, r.clock)
	in.Attach(r.link)
	n, err := in.CatchUp(bg, r.link)
	if err != nil {
		t.Fatalf("CatchUp under a 50 calls a minute limit: %v (%d carried)", err, n)
	}
	history, replies := cs.counts()
	if n != 60 || cs.limited == 0 || history+replies > 60+1+cs.limited {
		t.Fatalf("carried %d, %d history and %d replies calls, %d limited", n, history, replies, cs.limited)
	}
	for _, d := range r.clock.Sleeps() {
		if d == 30*time.Second {
			return
		}
	}
	t.Fatalf("catch-up did not wait for Retry-After: %v", r.clock.Sleeps())
}

// Finding 2: a journal write that fails after the Slack post never posts
// again: the next pass writes only the journal.
func TestOutboundJournalFailureDoesNotPostAgain(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("01JA0000000000000000000001", "post.report", "hello", nil)
	for i := 0; i < 5; i++ {
		r.jr.FailRecord(errors.New("journal down"))
	}
	for i := 0; i < 5; i++ {
		if _, err := out.Pump(bg, r.link); err == nil {
			t.Fatalf("pass %d: want the journal error", i)
		}
	}
	if _, err := out.Pump(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if n := len(r.slack.Sent()); n != 1 {
		t.Fatalf("one post, Slack got %d messages", n)
	}
	pairs := 0
	for _, e := range r.jr.Entries() {
		if e.Type == core.EntryPair && e.EventID == "01JA0000000000000000000001" {
			pairs++
		}
	}
	if pairs != 1 {
		t.Fatalf("the journal holds %d pairs of the post, want 1", pairs)
	}
	if cur, _ := r.state.OutCursor(r.link); cur != 1 {
		t.Fatalf("out cursor %d, want 1", cur)
	}
}

// Finding 2: a journal write that fails after the append never appends
// again: the retry writes only the journal.
func TestInboundJournalFailureDoesNotAppendAgain(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	m := r.slack.Say("C1", "U1", "hello")
	in.Enqueue(m)
	for i := 0; i < 5; i++ {
		r.jr.FailRecord(errors.New("journal down"))
		if _, err := in.Drain(bg, r.link); err == nil {
			t.Fatal("want the journal error")
		}
	}
	if _, err := in.Drain(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if n := len(r.rows()); n != 1 {
		t.Fatalf("one Slack message, %d rows", n)
	}
	pairs := 0
	for _, e := range r.jr.Entries() {
		if e.Type == core.EntryPair && e.TS == m.TS {
			pairs++
		}
	}
	if pairs != 1 || in.Queued(r.link) != 0 {
		t.Fatalf("journal pairs %d, queued %d", pairs, in.Queued(r.link))
	}
}

// Finding 2, the withdraw path: the same for the post that withdraws a
// deleted message.
func TestWithdrawJournalFailureDoesNotAppendAgain(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	m := r.slack.Say("C1", "U1", "secret")
	if _, err := in.HandleMessage(bg, m); err != nil {
		t.Fatal(err)
	}
	del := r.slack.Add(core.Message{Channel: "C1", User: "U1", Subtype: "message_deleted", DeletedTS: m.TS})
	for i := 0; i < 3; i++ {
		r.jr.FailRecord(errors.New("journal down"))
		if _, err := in.HandleMessage(bg, del); err == nil {
			t.Fatal("want the journal error")
		}
	}
	if _, err := in.HandleMessage(bg, del); err != nil {
		t.Fatal(err)
	}
	if n := len(r.rows()); n != 2 {
		t.Fatalf("a message and its withdrawal: %d rows", n)
	}
}

// Finding 3: the per-user window counts the messages' own Slack time.
// 25 messages 10 minutes apart, read by one catch-up, are all carried.
func TestRateWindowUsesTheMessageTime(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	base := r.clock.Now().Add(time.Hour)
	for i := 0; i < 25; i++ {
		r.slack.Add(core.Message{Channel: "C1", User: "U1", Text: fmt.Sprintf("m%d", i), TS: core.TSOf(base.Add(time.Duration(i) * 10 * time.Minute))})
	}
	r.clock.Advance(6 * time.Hour)
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if n := len(r.rows()); n != 25 {
		t.Fatalf("25 messages 10 minutes apart: %d rows, %d dropped", n, r.obs.count(core.ObsDropped))
	}
}

// Finding 3: a failed append spends no budget, so a message is never
// dropped by its own retries.
func TestRateBudgetIsSpentOnlyByAnAppend(t *testing.T) {
	r := newRig(t)
	r.started(t)
	in := r.inbound(core.InboundConfig{PerUserPerMinute: 3})
	in.Enqueue(r.slack.Say("C1", "U1", "one message"))
	var b core.Backoff
	for i := 0; i < 3; i++ {
		r.conv.Fail("Append", errors.New("statefs down"))
		if _, err := in.Drain(bg, r.link); err == nil {
			t.Fatal("want the append error")
		}
		r.clock.Advance(b.Next())
	}
	if _, err := in.Drain(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if len(r.rows()) != 1 || r.obs.count(core.ObsDropped) != 0 {
		t.Fatalf("rows %d, dropped %d", len(r.rows()), r.obs.count(core.ObsDropped))
	}
}

// Finding 3: a drop is final. A reply over the limit is dropped once,
// recorded, and a later catch-up (also after a restart from the journal)
// does not carry it.
func TestRateDropIsFinal(t *testing.T) {
	r := newRig(t)
	out, in := r.started(t)
	root := sentRoots(t, r, out, 1)[0]
	for i := 0; i < 25; i++ {
		r.slack.Reply("C1", root, "U1", fmt.Sprintf("r%d", i)) // 1 s apart
	}
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if n := len(r.rows()); n != 21 || r.obs.count(core.ObsDropped) != 5 {
		t.Fatalf("rows %d (want the report and 20 replies), dropped %d", n, r.obs.count(core.ObsDropped))
	}
	r.clock.Advance(time.Hour) // a thread sweep finds the later reply
	msgs := r.slack.Messages("C1")
	later := core.TSOf(core.TSTime(msgs[len(msgs)-1].TS).Add(10 * time.Minute))
	r.slack.Add(core.Message{Channel: "C1", ThreadTS: root, User: "U1", Text: "later", TS: later})
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if n := len(r.rows()); n != 22 {
		t.Fatalf("rows %d: a dropped reply came back", n)
	}

	// A restart: the state from the journal knows the drops too.
	st, err := core.LoadState(bg, r.jr, 0, 0, 0, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	in2 := core.NewInbound(core.InboundConfig{State: st}, r.conv, r.slack, r.jr, r.clock)
	in2.Attach(r.link)
	if _, err := in2.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if n := len(r.rows()); n != 22 {
		t.Fatalf("rows %d after a restart: a dropped reply came back", n)
	}
}

// Finding 4: statefs invitation URLs and tokens are secrets; ordinary
// text is not.
func TestLooksSecretInvitationsAndEnrollments(t *testing.T) {
	tok := "0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	for _, s := range []string{
		"https://directory.example.com/enroll?p=1#in_" + tok,
		"https://directory.example.com/enroll#in_" + tok,
		"https://directory.example.com/enroll#en_" + tok,
		"https://directory.example.com/enroll?p=1#en_" + tok,
		"/enroll?token=in_abcdef123456",
		"token in_" + tok,
		"token: en_" + tok,
		"(in_" + tok + ")",
	} {
		if !core.LooksSecret(s) {
			t.Errorf("not caught: %s", s)
		}
	}
	for _, s := range []string{
		"the in_queue_full metric", "statefs_slack_in_queue_full_total", "check in_progress_items_for_the_nightly_report",
		"https://directory.example.com/enroll", "see /enroll for help", "join in with us", "en_US and in_IN locales",
		"maintain_compatibility_with_old_clients_please",
	} {
		if core.LooksSecret(s) {
			t.Errorf("ordinary text caught: %s", s)
		}
	}
}

// Finding 8: SkipToNow moves the in cursor and the floor to the present,
// in the journal: nothing written before, top-level or in a thread, is
// carried, also after a restart.
func TestSkipToNowCarriesNothingOfThePast(t *testing.T) {
	r := newRig(t)
	out, in := r.started(t)
	root := sentRoots(t, r, out, 1)[0]
	r.slack.Say("C1", "U1", "said while private")
	hidden := r.slack.Reply("C1", root, "U2", "replied while private")
	r.clock.Advance(time.Hour) // past every fake ts so far

	r.jr.FailRecord(errors.New("journal down"))
	if err := in.SkipToNow(bg, r.link); err == nil {
		t.Fatal("a journal failure was hidden")
	}
	if err := in.SkipToNow(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 0 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	if res, _ := in.HandleMessage(bg, hidden); res != core.ResultIgnored {
		t.Fatalf("a message from before the floor came in live: %v", res)
	}
	st, err := core.LoadState(bg, r.jr, 0, 0, 0, r.clock)
	if err != nil || st.InFloor(r.link) == "" || st.InFloor(r.link) != r.state.InFloor(r.link) {
		t.Fatalf("the floor is not in the journal: %v", err)
	}
	after := r.slack.Add(core.Message{Channel: "C1", User: "U1", ThreadTS: root, Text: "after", TS: core.TSOf(r.clock.Now().Add(time.Second))})
	r.clock.Advance(time.Hour) // a thread sweep reads the old thread
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 1 {
		t.Fatalf("CatchUp after = %d, %v", n, err)
	}
	if rows := r.rows(); len(rows) != 2 || rows[1].Text != "after" {
		t.Fatalf("rows %+v", rows)
	}
	_ = after
}

// A catch-up pass that stops at a failed message marks as read only the
// threads whose replies all came before it.
func TestCatchUpMarksOnlyTheThreadsItFinished(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	roots := sentRoots(t, r, out, 2)
	r.slack.Reply("C1", roots[0], "U1", "a1")
	r.slack.Reply("C1", roots[1], "U1", "b1")
	r.slack.Reply("C1", roots[1], "U1", "b2")
	cs := &countingSlack{FakeSlack: r.slack, clock: r.clock}
	in := core.NewInbound(core.InboundConfig{State: r.state}, r.conv, cs, r.jr, r.clock)
	in.Attach(r.link)
	r.conv.Fail("Append", nil)
	r.conv.Fail("Append", nil)
	r.conv.Fail("Append", errors.New("statefs down")) // b2
	if _, err := in.CatchUp(bg, r.link); err == nil {
		t.Fatal("want the append error")
	}
	if got := r.state.ThreadRead("C1", roots[0]); got == "" {
		t.Fatal("the finished thread is not marked")
	}
	if got := r.state.ThreadRead("C1", roots[1]); got != "" {
		t.Fatalf("the unfinished thread is marked %q", got)
	}
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 1 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	if _, replies := cs.counts(); replies != 3 {
		t.Fatalf("replies calls %d, want 2 then 1", replies)
	}
}

// A catch-up that waits for Retry-After stops when its context ends.
func TestCatchUpWaitEndsWithTheContext(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	r.slack.Fail("History", &core.RateLimitError{After: time.Second})
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := in.CatchUp(ctx, r.link); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

// The thread marks stay bounded.
func TestThreadMarksAreBounded(t *testing.T) {
	clock := core.NewFakeClock(t0)
	st := core.NewState(2, 0, clock)
	st.SetThreadRead("C1", core.TSOf(t0.Add(-8*24*time.Hour)), "1.1")
	st.SetThreadRead("C1", core.TSOf(t0.Add(-time.Hour)), "1.1")
	st.SetThreadRead("C1", core.TSOf(t0.Add(-2*time.Hour)), "1.1") // the old one goes
	if st.ThreadRead("C1", core.TSOf(t0.Add(-8*24*time.Hour))) != "" || st.ThreadRead("C1", core.TSOf(t0.Add(-time.Hour))) == "" {
		t.Fatal("an old thread mark was kept")
	}
	st.SetThreadRead("C1", core.TSOf(t0.Add(-3*time.Hour)), "1.1") // all recent: all go
	if st.ThreadRead("C1", core.TSOf(t0.Add(-time.Hour))) != "" {
		t.Fatal("the marks grew past the bound")
	}
}
