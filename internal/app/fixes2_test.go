package app

// Regression tests for the second review of PR #2 (findings N2 and N4).
// Each one failed on 5451117.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// N2: checks that fail without a refusal, three in a row, stop a running
// link: a sign-in that keeps failing must not leave it "running" for
// ever. The link is not ready, and the stop is counted.
func TestThreeCheckErrorsInARowStopTheLink(t *testing.T) {
	w := newWorld(t, one)
	w.start(t)
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	for i := 0; i < 3; i++ {
		w.conv.Fail("Resolve", errors.New("sign in: token exchange: HTTP 500"))
	}
	eventually(t, "the link stopped", func() bool { return w.runner.Running() == 0 })
	if code, _ := w.get(t, "/readyz"); code != 503 {
		t.Fatalf("/readyz %d with no link running", code)
	}
	if _, metrics := w.get(t, "/metrics"); !strings.Contains(metrics, `statefs_slack_links_refused_total{reason="error"}`) {
		t.Fatalf("the stop is not counted:\n%s", metrics)
	}
	// The errors are over: the next check starts it again.
	eventually(t, "the link again", func() bool { return w.runner.Running() == 1 })
}

// N2: errors that are not in a row do not stop the link: a check that
// passes starts the count again.
func TestCheckErrorsNotInARowKeepTheLinkRunning(t *testing.T) {
	w := newWorld(t, one)
	w.start(t)
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	for i := 0; i < 3; i++ {
		w.conv.Fail("Resolve", errors.New("directory did not answer"))
		w.conv.Fail("Resolve", errors.New("directory did not answer"))
		w.conv.Fail("Resolve", nil) // a check that passes
	}
	time.Sleep(500 * time.Millisecond)
	if got := w.order.get(); slices.Contains(got, "link stopped") {
		t.Fatalf("errors that were not three in a row stopped the link: %v", got)
	}
}

// N4: a message written while the channel was public, that the bridge had
// not carried yet when the channel was shared, arrives when the link
// runs again. A message written while it was refused does not.
func TestResumeCarriesWhatWasWrittenWhilePublic(t *testing.T) {
	w := newWorld(t, one)
	w.runner.cfg.CatchUp = time.Hour // only the pass at the start of a run
	w.slack.AddUser("U1", "dana")
	w.start(t)
	eventually(t, "the link and its first catch-up", func() bool {
		_, ok := w.state.InCursor(one)
		return w.runner.Running() == 1 && ok
	})
	// Written while public; the listener lost it, so catch-up must read it.
	w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "public, not carried yet", TS: core.TSOf(time.Now())})
	time.Sleep(150 * time.Millisecond) // checks pass after it

	w.slack.AddChannel(core.Channel{ID: "C1", Name: "one", ExtShared: true, Member: true})
	eventually(t, "the refusal", func() bool { return w.runner.Running() == 0 })
	w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "said while refused", TS: core.TSOf(time.Now())})
	time.Sleep(10 * time.Millisecond)

	w.slack.AddChannel(core.Channel{ID: "C1", Name: "one", Member: true})
	eventually(t, "the link again", func() bool { return w.runner.Running() == 1 })
	eventually(t, "the public message", func() bool { return slices.Contains(rowTexts(w, "one"), "public, not carried yet") })
	time.Sleep(200 * time.Millisecond)
	if slices.Contains(rowTexts(w, "one"), "said while refused") {
		t.Fatalf("a message written while refused was carried: %q", rowTexts(w, "one"))
	}
}

// failingHide makes Hide fail while failing is set: the journal is down.
type failingHide struct {
	loggingIn
	failing *atomic.Bool
	tries   *atomic.Int32
}

func (f failingHide) Hide(ctx context.Context, l core.Link, publicUntil time.Time) error {
	f.tries.Add(1)
	if f.failing.Load() {
		return errors.New("journal down")
	}
	return f.loggingIn.Hide(ctx, l, publicUntil)
}

// N4: a refusal that the journal could not record is recorded before the
// link runs again, so what was written while refused is still skipped.
func TestARefusalTheJournalMissedIsRecordedBeforeTheLinkRuns(t *testing.T) {
	w := newWorld(t, one)
	failing, tries := &atomic.Bool{}, &atomic.Int32{}
	w.runner.parts.In = failingHide{loggingIn{w.in, w.order}, failing, tries}
	w.slack.AddUser("U1", "dana")
	w.start(t)
	eventually(t, "the link and its first catch-up", func() bool {
		_, ok := w.state.InCursor(one)
		return w.runner.Running() == 1 && ok
	})
	failing.Store(true)
	w.slack.AddChannel(core.Channel{ID: "C1", Name: "one", ExtShared: true, Member: true})
	eventually(t, "the refusal, twice", func() bool { return w.runner.Running() == 0 && tries.Load() >= 2 })
	w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "said while refused", TS: core.TSOf(time.Now())})
	time.Sleep(10 * time.Millisecond)

	w.slack.AddChannel(core.Channel{ID: "C1", Name: "one", Member: true})
	eventually(t, "the link again", func() bool { return w.runner.Running() == 1 })
	n := tries.Load()
	eventually(t, "Hide tried again before the loops", func() bool { return tries.Load() > n })
	failing.Store(false)
	eventually(t, "the refusal recorded", func() bool { _, ok := w.state.Hidden(one); return !ok && w.state.InFloor(one) != "" })
	w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "said after", TS: core.TSOf(time.Now())})
	eventually(t, "a message after the resume", func() bool { return slices.Contains(rowTexts(w, "one"), "said after") })
	if slices.Contains(rowTexts(w, "one"), "said while refused") {
		t.Fatalf("a message written while refused was carried: %q", rowTexts(w, "one"))
	}
}

// Final review: a short outage of the directory or of Slack (a restart,
// a 429, a 5xx) makes several checks fail in a row within seconds. That
// must not stop a healthy link: its queue would be dropped and its delete
// events lost. A running link stops only when its checks have kept
// failing for CheckErrorsFor as well.
func TestAShortRunOfCheckErrorsKeepsTheLinkRunning(t *testing.T) {
	w := newWorld(t, one)
	w.runner.cfg.CheckErrorsFor = time.Hour
	w.start(t)
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	for i := 0; i < 6; i++ {
		w.conv.Fail("Resolve", errors.New("directory did not answer"))
	}
	time.Sleep(600 * time.Millisecond) // six checks fail, 40 ms apart
	if got := w.order.get(); slices.Contains(got, "link stopped") || w.runner.Running() != 1 {
		t.Fatalf("a short run of check errors stopped the link: running %d, %v", w.runner.Running(), got)
	}
}
