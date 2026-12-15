package app

// Regression tests for the review of PR #2 (findings 1, 7 and 8). Each
// one failed on d210de1.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

func rowTexts(w *world, conversation string) []string {
	id, _ := w.conv.Resolve(context.Background(), conversation)
	var out []string
	for _, p := range w.conv.Rows(id) {
		out = append(out, p.Text)
	}
	return out
}

// Finding 1: a catch-up that fails and backs off does not hold back the
// queue: Drain runs on its own.
func TestDrainIsNotBlockedByCatchUp(t *testing.T) {
	w := newWorld(t, one)
	w.slack.AddUser("U1", "dana")
	w.start(t)
	eventually(t, "the link and its first catch-up", func() bool {
		_, ok := w.state.InCursor(one)
		return w.runner.Running() == 1 && ok
	})
	for i := 0; i < 30; i++ {
		w.slack.Fail("History", errors.New("slack history is down"))
	}
	time.Sleep(200 * time.Millisecond) // a catch-up tick fails and backs off

	m := w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "live while catch-up backs off", TS: core.TSOf(time.Now())})
	if !w.in.Enqueue(m) {
		t.Fatal("the queue refused the message")
	}
	eventually(t, "the queued message", func() bool {
		return slices.Contains(rowTexts(w, "one"), "live while catch-up backs off")
	})
}

// Finding 7: an error of the check that is not a refusal (the directory
// did not answer) leaves a running link running.
func TestATransientCheckErrorKeepsTheLinkRunning(t *testing.T) {
	w := newWorld(t, one)
	w.start(t)
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	w.conv.Fail("Resolve", errors.New("directory did not answer"))
	time.Sleep(200 * time.Millisecond) // several rechecks
	if got := w.order.get(); slices.Contains(got, "link stopped") {
		t.Fatalf("a transient check error stopped the link: %v", got)
	}
	if w.runner.Running() != 1 {
		t.Fatal("the link does not run")
	}
	_, metrics := w.get(t, "/metrics")
	if strings.Contains(metrics, `statefs_slack_links_refused_total{reason="error"}`) {
		t.Fatalf("a running link's transient error was counted as a refusal:\n%s", metrics)
	}
}

// Finding 7: a transient error is checked again soon, not after a full
// recheck period.
func TestATransientCheckErrorIsRetriedSooner(t *testing.T) {
	w := newWorld(t, one)
	w.runner.cfg.Recheck = time.Hour
	w.conv.Fail("Resolve", errors.New("directory did not answer"))
	w.start(t)
	eventually(t, "the link after a quick second check", func() bool { return w.runner.Running() == 1 })
}

// Finding 8: what was written in the channel while it was private is not
// carried when the link runs again.
func TestResumeAfterPrivateSkipsWhatWasWrittenMeanwhile(t *testing.T) {
	w := newWorld(t, one)
	w.slack.AddUser("U1", "dana")
	w.start(t)
	eventually(t, "the link and its first catch-up", func() bool {
		_, ok := w.state.InCursor(one)
		return w.runner.Running() == 1 && ok
	})
	root := w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "public root", TS: core.TSOf(time.Now())})
	w.in.Enqueue(root)
	eventually(t, "the root", func() bool { return slices.Contains(rowTexts(w, "one"), "public root") })

	w.slack.AddChannel(core.Channel{ID: "C1", Name: "one", Private: true, Member: true})
	eventually(t, "the refusal", func() bool { return w.runner.Running() == 0 })
	w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "said while private", TS: core.TSOf(time.Now())})
	w.slack.Add(core.Message{Channel: "C1", User: "U1", ThreadTS: root.TS, Text: "replied while private", TS: core.TSOf(time.Now())})
	time.Sleep(10 * time.Millisecond)

	w.slack.AddChannel(core.Channel{ID: "C1", Name: "one", Member: true})
	// The link counts as running a moment before it has skipped what was
	// written meanwhile; a message of that moment is skipped too.
	eventually(t, "the link again", func() bool {
		_, hidden := w.state.Hidden(one)
		return w.runner.Running() == 1 && !hidden
	})
	w.slack.Add(core.Message{Channel: "C1", User: "U1", Text: "said after", TS: core.TSOf(time.Now())})
	eventually(t, "a message after the resume", func() bool { return slices.Contains(rowTexts(w, "one"), "said after") })
	time.Sleep(200 * time.Millisecond) // more catch-ups
	got := rowTexts(w, "one")
	if slices.Contains(got, "said while private") || slices.Contains(got, "replied while private") {
		t.Fatalf("the private period was carried: %q", got)
	}
}
