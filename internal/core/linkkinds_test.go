package core_test

import (
	"context"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// again is the bridge after a stop and a start: the state comes from the
// journal only, as it does when the worker sees that a link changed.
func (r *rig) again(t *testing.T) *core.Outbound {
	t.Helper()
	s, err := core.LoadState(bg, r.jr, 0, 0, 0, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	r.state = s
	return r.outbound(core.OutboundConfig{})
}

// An admin changes the kinds of a link that runs. The bridge starts again
// from the same cursor and the same pairs.
func TestOtherKindsOnALinkKeepTheCursorAndTheThreads(t *testing.T) {
	r := newRig(t)
	out, _ := r.started(t)
	r.post("Q", "post.question", "who takes it?", nil)
	r.post("OLD", "post.claim", "left out then", nil)
	if n, err := out.Pump(bg, r.link); n != 1 || err != nil {
		t.Fatal(n, err)
	}

	r.link.Kinds = append([]string{"post.claim"}, core.TalkKinds...)
	r.post("NEW", "post.claim", "written while the bridge starts again", func(p *core.Post) { p.ReplyTo, p.Thread = "Q", "Q" })
	out = r.again(t)
	if n, err := out.Pump(bg, r.link); n != 1 || err != nil {
		t.Fatalf("Pump = %d, %v: want the new claim only", n, err)
	}
	sent := r.slack.Sent()
	if len(sent) != 2 || sent[1].Markdown != "written while the bridge starts again" {
		t.Fatalf("sent %+v", sent)
	}
	if sent[1].ThreadTS == "" {
		t.Error("the thread of the question is lost")
	}

	r.link.Kinds = nil // back to the default
	r.post("LATER", "post.claim", "left out again", nil)
	r.post("R", "post.report", "shown", nil)
	out = r.again(t)
	if n, err := out.Pump(bg, r.link); n != 1 || err != nil {
		t.Fatalf("Pump = %d, %v: want the report only", n, err)
	}
}

// stopJournal and stopSlack end the context of the bridge at the worst
// moment, and refuse a call whose context has ended, as the real ones do.
type stopSlack struct {
	*core.FakeSlack
	stop func()
}

func (s stopSlack) Post(ctx context.Context, m core.OutMessage) (string, error) {
	s.stop()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return s.FakeSlack.Post(ctx, m)
}

type stopJournal struct{ *core.FakeJournal }

func (j stopJournal) Record(ctx context.Context, e []core.JournalEntry) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return j.FakeJournal.Record(ctx, e)
}

func TestAStopWhileAMessageGoesOutDoesNotSendItAgain(t *testing.T) {
	r := newRig(t)
	_, _ = r.started(t)
	r.post("A", "post.report", "one time", nil)
	r.post("B", "post.report", "after the stop", nil)

	ctx, stop := context.WithCancel(bg)
	defer stop()
	out := core.NewOutbound(core.OutboundConfig{State: r.state, Identity: "slack-gateway", Pace: time.Nanosecond}, r.conv, stopSlack{r.slack, stop}, stopJournal{r.jr}, r.clock)
	if n, err := out.Pump(ctx, r.link); n != 1 || err == nil {
		t.Fatalf("Pump = %d, %v: want the first message, then the stop", n, err)
	}
	if n, err := r.again(t).Pump(bg, r.link); n != 1 || err != nil {
		t.Fatalf("Pump after the start = %d, %v: want the second message only", n, err)
	}
	if sent := r.slack.Sent(); len(sent) != 2 || sent[0].Markdown != "one time" || sent[1].Markdown != "after the stop" {
		t.Fatalf("sent %+v", sent)
	}
}
