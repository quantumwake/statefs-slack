package core_test

// Regression tests for the second review of PR #2 (findings N1, N3 and
// N4). Each one failed on 5451117.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// scriptedJournal runs a hook before each Record. The hook may block, or
// answer an error that the write then answers.
type scriptedJournal struct {
	*core.FakeJournal
	mu   sync.Mutex
	hook func(entries []core.JournalEntry) error
}

func (s *scriptedJournal) setHook(h func([]core.JournalEntry) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = h
}

func (s *scriptedJournal) Record(ctx context.Context, entries []core.JournalEntry) error {
	s.mu.Lock()
	h := s.hook
	s.mu.Unlock()
	if h != nil {
		if err := h(entries); err != nil {
			return err
		}
	}
	return s.FakeJournal.Record(ctx, entries)
}

// holds tells if the rows hold the pair of a Slack ts.
func holds(entries []core.JournalEntry, ts string) bool {
	return slices.ContainsFunc(entries, func(e core.JournalEntry) bool { return e.Type == core.EntryPair && e.TS == ts })
}

// pairsOf counts the journal pairs of a Slack ts.
func pairsOf(entries []core.JournalEntry, ts string) int {
	n := 0
	for _, e := range entries {
		if e.Type == core.EntryPair && e.TS == ts {
			n++
		}
	}
	return n
}

// N1: the queue loop and catch-up both write the rows that wait. A slow
// write of row A by Drain, while catch-up writes A, appends B and fails
// to write B, must not remove B when it returns: B is written later, and
// A is written once.
func TestPendingRowSurvivesOverlappingDrainAndCatchUp(t *testing.T) {
	r := newRig(t)
	r.started(t)
	sj := &scriptedJournal{FakeJournal: r.jr}
	in := core.NewInbound(core.InboundConfig{State: r.state, Observe: r.obs.observe}, r.conv, r.slack, sj, r.clock)
	in.Attach(r.link)

	a := r.slack.Say("C1", "U1", "A")
	sj.setHook(func(e []core.JournalEntry) error {
		if holds(e, a.TS) {
			return errors.New("journal down")
		}
		return nil
	})
	if _, err := in.HandleMessage(bg, a); err == nil {
		t.Fatal("want the journal error: A waits to be written")
	}
	b := r.slack.Say("C1", "U2", "B")

	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var bFailed bool
	sj.setHook(func(e []core.JournalEntry) error {
		switch {
		case holds(e, a.TS) && !holds(e, b.TS):
			blocked := false
			once.Do(func() { blocked = true })
			if blocked {
				close(started)
				<-release // Drain's slow write of A
			}
		case holds(e, b.TS) && !bFailed:
			bFailed = true
			return errors.New("journal down")
		}
		return nil
	})

	drained := make(chan error, 1)
	go func() { _, err := in.Drain(bg, r.link); drained <- err }()
	<-started
	caught := make(chan error, 1)
	go func() { _, err := in.CatchUp(bg, r.link); caught <- err }()
	select {
	case <-caught: // the old code: catch-up ran beside the slow write
		caught <- nil
	case <-time.After(300 * time.Millisecond): // catch-up waits for the link
	}
	close(release)
	for _, c := range []chan error{drained, caught} {
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatal("Drain or CatchUp did not return")
		}
	}

	sj.setHook(nil)
	if _, err := in.Drain(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	got := r.jr.Entries()
	if pairsOf(got, b.TS) != 1 {
		t.Fatalf("the journal holds %d pairs of B, want 1: B was carried and its row was lost", pairsOf(got, b.TS))
	}
	if pairsOf(got, a.TS) != 1 {
		t.Fatalf("the journal holds %d pairs of A, want 1", pairsOf(got, a.TS))
	}
	if n := len(r.rows()); n != 2 {
		t.Fatalf("rows %d, want A and B once", n)
	}
}

// afterSlack records the after of each History call.
type afterSlack struct {
	*core.FakeSlack
	mu     sync.Mutex
	afters []string
}

func (s *afterSlack) History(ctx context.Context, channel, after string, max int) ([]core.Message, error) {
	s.mu.Lock()
	s.afters = append(s.afters, after)
	s.mu.Unlock()
	return s.FakeSlack.History(ctx, channel, after, max)
}

func (s *afterSlack) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.afters[len(s.afters)-1]
}

// N3: a catch-up pass reads history from the in cursor. Only a thread
// sweep (the first pass of a run, a full queue, and once an hour) reads
// it from the oldest recent root, to learn of replies the listener
// missed in older threads.
func TestCatchUpReadsHistoryFromTheCursorBetweenSweeps(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	roots := sentRoots(t, r, out, 60)
	as := &afterSlack{FakeSlack: r.slack}
	in := core.NewInbound(core.InboundConfig{State: r.state, Observe: r.obs.observe, QueueSize: 1}, r.conv, as, r.jr, r.clock)
	in.Attach(r.link)

	// The first pass of a run sweeps.
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if got := as.last(); core.TSAfter(got, roots[0]) {
		t.Fatalf("the first pass read history after %s, want from the oldest root %s", got, roots[0])
	}
	cursor, _ := r.state.InCursor(r.link)

	// A reply the listener missed, in an old thread: the next pass reads
	// from the cursor only, and does not see it.
	missed := r.slack.Reply("C1", roots[7], "U1", "missed live")
	r.clock.Advance(5 * time.Minute)
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 0 {
		t.Fatalf("CatchUp = %d, %v", n, err)
	}
	if got := as.last(); got != cursor {
		t.Fatalf("a pass between sweeps read history after %q, want after the cursor %q", got, cursor)
	}

	// An hour after the last sweep, the pass sweeps and carries it.
	r.clock.Advance(time.Hour)
	if n, err := in.CatchUp(bg, r.link); err != nil || n != 1 {
		t.Fatalf("the sweep pass = %d, %v", n, err)
	}
	if rows := r.rows(); rows[len(rows)-1].Text != missed.Text {
		t.Fatalf("the missed reply did not arrive: %+v", rows[len(rows)-1])
	}

	// A full queue sweeps at once.
	r.slack.Reply("C1", roots[9], "U2", "lost to a full queue")
	in.Enqueue(r.slack.Say("C1", "U1", "q1"))
	in.Enqueue(r.slack.Say("C1", "U1", "q2")) // refused: the queue is full
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.rows(), func(p core.Post) bool { return p.Text == "lost to a full queue" }) {
		t.Fatal("a full queue did not make the next pass sweep")
	}
}

// N4: Hide records how far the channel was seen public, in the journal;
// Resume, also after a restart, carries what was written up to then and
// not carried yet, and skips what was written after.
func TestHideAndResumeCarryOnlyWhatWasPublic(t *testing.T) {
	r := newRig(t)
	out, in := r.started(t)
	root := sentRoots(t, r, out, 1)[0]
	if _, err := in.CatchUp(bg, r.link); err != nil {
		t.Fatal(err)
	}
	public := r.slack.Say("C1", "U1", "public, not carried yet")
	publicReply := r.slack.Reply("C1", root, "U2", "public reply, not carried yet")
	until := core.TSTime(publicReply.TS)
	r.slack.Say("C1", "U1", "said while refused")
	r.slack.Reply("C1", root, "U2", "replied while refused")
	r.clock.Advance(time.Hour) // past every fake ts so far

	r.jr.FailRecord(errors.New("journal down"))
	if err := in.Hide(bg, r.link, until); err == nil {
		t.Fatal("a journal failure was hidden")
	}
	if _, hidden := r.state.Hidden(r.link); hidden {
		t.Fatal("hidden in memory, not in the journal")
	}
	if err := in.Hide(bg, r.link, until); err != nil {
		t.Fatal(err)
	}
	if err := in.Hide(bg, r.link, until.Add(time.Hour)); err != nil { // a later refusal keeps the first time
		t.Fatal(err)
	}

	// A restart while refused: the journal knows.
	st, err := core.LoadState(bg, r.jr, 0, 0, 0, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	if ts, hidden := st.Hidden(r.link); !hidden || ts != core.TSOf(until) {
		t.Fatalf("hidden after a restart: %q %v, want %q", ts, hidden, core.TSOf(until))
	}
	in2 := core.NewInbound(core.InboundConfig{State: st}, r.conv, r.slack, r.jr, r.clock)
	in2.Attach(r.link)
	r.slack.Fail("History", errors.New("slack down"))
	if skipped, err := in2.Resume(bg, r.link); !skipped || err == nil {
		t.Fatalf("Resume with Slack down = %v, %v", skipped, err)
	}
	if skipped, err := in2.Resume(bg, r.link); !skipped || err != nil {
		t.Fatalf("Resume = %v, %v", skipped, err)
	}
	if n, err := in2.CatchUp(bg, r.link); err != nil || n != 0 {
		t.Fatalf("CatchUp after the resume = %d, %v", n, err)
	}
	var texts []string
	for _, p := range r.rows() {
		texts = append(texts, p.Text)
	}
	if !slices.Contains(texts, public.Text) || !slices.Contains(texts, publicReply.Text) {
		t.Fatalf("what was written while public did not arrive: %q", texts)
	}
	if slices.Contains(texts, "said while refused") || slices.Contains(texts, "replied while refused") {
		t.Fatalf("what was written while refused was carried: %q", texts)
	}
	if _, hidden := st.Hidden(r.link); hidden {
		t.Fatal("still hidden after the resume")
	}
	if skipped, err := in2.Resume(bg, r.link); skipped || err != nil {
		t.Fatalf("a second Resume = %v, %v", skipped, err)
	}
	if st2, _ := core.LoadState(bg, r.jr, 0, 0, 0, r.clock); func() bool { _, h := st2.Hidden(r.link); return h }() {
		t.Fatal("the floor row did not end the hidden row")
	}
}

// N4: a link refused before any check passed in this run is public up to
// its in cursor; one that never ran skips to now.
func TestHideWithNoPassingCheck(t *testing.T) {
	r := newRig(t)
	_, in := r.started(t)
	cursor, _ := r.state.InCursor(r.link)
	if err := in.Hide(bg, r.link, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if ts, _ := r.state.Hidden(r.link); ts != cursor {
		t.Fatalf("hidden up to %q, want the cursor %q", ts, cursor)
	}

	fresh := newRig(t)
	never := fresh.inbound(core.InboundConfig{})
	if err := never.Hide(bg, fresh.link, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if skipped, err := never.Resume(bg, fresh.link); !skipped || err != nil {
		t.Fatalf("Resume = %v, %v", skipped, err)
	}
	if floor := fresh.state.InFloor(fresh.link); floor == "" {
		t.Fatal("no floor")
	}
}
