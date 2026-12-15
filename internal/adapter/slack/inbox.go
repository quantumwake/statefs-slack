package slack

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// InboxConfig configures InboxListener.
type InboxConfig struct {
	// Tenant is the organization whose rows the listener reads, and Team
	// its Slack workspace: an event of another workspace is dropped.
	Tenant, Team string
	// Poll is how long the listener waits for a wake before it reads the
	// inbox again (default 30 seconds; the wake itself is LISTEN).
	Poll time.Duration
	// MaxAge is how old a row may be before it is dropped, not handled
	// (default core.InboxTTL).
	MaxAge time.Duration
	// StopOnRevoked makes Run stop with core.ErrAuthRevoked when a row
	// holds app_uninstalled or tokens_revoked, as Socket Mode's listener
	// does.
	StopOnRevoked bool
	// Since is when the organization's record was last written. A
	// revocation from before it (by its event_time, or else by when the
	// row arrived) belongs to the install before this one, and is
	// ignored. Zero: every revocation counts.
	Since time.Time
	// Ask carries a question of /statefs ask, and Decide a click on Approve
	// or Refuse. When one answers an error, the row stays and is tried
	// again. nil: the row is dropped.
	Ask    func(ctx context.Context, a core.Ask) error
	Decide func(ctx context.Context, d core.Decision) error
	Clock  core.Clock
	Log    *slog.Logger
}

// InboxListener is the driving adapter of an organization that Add to
// Slack installed: it reads the organization's rows from the inbox, in
// order, maps each to a core.Message with the code that Socket Mode uses
// (Client.ParseEvent), hands it to the sink, and deletes the row. It does
// the job of Listener for an organization whose events come over HTTPS.
type InboxListener struct {
	c     *Client
	inbox core.Inbox
	sink  core.MessageSink
	cfg   InboxConfig

	connected atomic.Bool
}

// NewInboxListener builds an InboxListener on a Client (for the permalink
// of a message), the inbox and a core.MessageSink.
func NewInboxListener(c *Client, inbox core.Inbox, sink core.MessageSink, cfg InboxConfig) *InboxListener {
	if cfg.Poll <= 0 {
		cfg.Poll = 30 * time.Second
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = core.InboxTTL
	}
	if cfg.Clock == nil {
		cfg.Clock = core.SystemClock{}
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &InboxListener{c: c, inbox: inbox, sink: sink, cfg: cfg}
}

// Connected tells if the last read of the inbox worked.
func (l *InboxListener) Connected() bool { return l.connected.Load() }

// batch is how many rows one read takes.
const batch = 100

// Run reads the inbox until ctx ends. It answers ctx.Err(), or an error
// that wraps core.ErrAuthRevoked when a row says so and StopOnRevoked is
// set.
func (l *InboxListener) Run(ctx context.Context) error {
	defer l.connected.Store(false)
	var lastDrop time.Time
	for ctx.Err() == nil {
		now := l.cfg.Clock.Now()
		if now.Sub(lastDrop) >= time.Minute {
			lastDrop = now
			if n, err := l.inbox.Drop(ctx, now.Add(-l.cfg.MaxAge)); err != nil {
				l.cfg.Log.Warn("inbox: could not drop old rows", "err", err)
			} else if n > 0 {
				l.cfg.Log.Warn("inbox: rows older than the limit were dropped; the catch-up reads what they held", "rows", n)
			}
		}
		rows, err := l.inbox.Next(ctx, l.cfg.Tenant, batch)
		if err != nil {
			l.connected.Store(false)
			if ctx.Err() == nil {
				l.cfg.Log.Warn("inbox: could not read", "err", err)
				_ = l.cfg.Clock.Sleep(ctx, l.cfg.Poll)
			}
			continue
		}
		l.connected.Store(true)
		kept := 0
		for _, row := range rows {
			if l.keep(ctx, row, now) {
				kept++
				continue
			}
			if err := l.handle(ctx, row, now); err != nil {
				return err
			}
		}
		switch {
		case len(rows) == 0:
			_ = l.inbox.Wait(ctx, l.cfg.Tenant, l.cfg.Poll)
		case kept == len(rows): // only rows that could not be carried yet
			_ = l.inbox.Wait(ctx, l.cfg.Tenant, retryWait)
		}
	}
	return ctx.Err()
}

// retryWait is how long a question or a click that failed waits for its
// next try.
const retryWait = 3 * time.Second

// carry answers what carries a row of the gateway itself: a question or a
// click. own is false for a row that holds an event of Slack.
func (l *InboxListener) carry(row core.InboxRow) (do func(ctx context.Context) error, team string, own bool) {
	if a, ok := core.ParseAsk(row.Payload); ok {
		a.Permalink = func(ts string) string { return l.c.permalink(a.Channel, ts, "") }
		if l.cfg.Ask == nil {
			return nil, a.Team, true
		}
		return func(ctx context.Context) error { return l.cfg.Ask(ctx, a) }, a.Team, true
	}
	if d, ok := core.ParseDecision(row.Payload); ok {
		if l.cfg.Decide == nil {
			return nil, d.Team, true
		}
		return func(ctx context.Context) error { return l.cfg.Decide(ctx, d) }, d.Team, true
	}
	return nil, "", false
}

// keep carries the question or the click of a row, and tells if the row
// must stay for another try. A message of Slack that is lost comes back from
// history; these do not, so their row is deleted only when they are done.
func (l *InboxListener) keep(ctx context.Context, row core.InboxRow, now time.Time) bool {
	do, team, own := l.carry(row)
	if !own || do == nil || team != l.cfg.Team || now.Sub(row.ReceivedAt) > l.cfg.MaxAge {
		return false
	}
	err := do(ctx)
	if err != nil && ctx.Err() == nil && !errors.Is(err, core.ErrNotRunning) {
		l.cfg.Log.Warn("inbox: a question or a click could not be carried; will try again", "event", row.EventID, "err", err)
	}
	return err != nil
}

// handle gives one row to the sink and deletes it. It answers an error
// only to stop Run: the revocation of the tokens.
func (l *InboxListener) handle(ctx context.Context, row core.InboxRow, now time.Time) error {
	defer func() {
		if err := l.inbox.Done(context.WithoutCancel(ctx), row.ID); err != nil {
			l.cfg.Log.Warn("inbox: could not delete a handled row", "err", err)
		}
	}()
	if now.Sub(row.ReceivedAt) > l.cfg.MaxAge {
		return nil
	}
	if _, _, own := l.carry(row); own {
		return nil // done, or nothing here carries it
	}
	ev, ok := l.c.ParseEvent(row.Payload)
	switch {
	case !ok:
		l.cfg.Log.Warn("inbox: a row is not an event and was dropped", "event", row.EventID)
	case ev.Team != l.cfg.Team:
		l.cfg.Log.Warn("inbox: an event of another workspace was dropped", "team", ev.Team, "want", l.cfg.Team, "type", ev.Type)
	case ev.Revoked && l.stale(ev, row):
		l.cfg.Log.Warn("inbox: a revocation older than the organization's record was ignored", "event", row.EventID, "type", ev.Type)
	case ev.Revoked && l.cfg.StopOnRevoked:
		return fmt.Errorf("inbox: %s: %w", ev.Type, core.ErrAuthRevoked)
	case ev.Message != nil:
		l.sink.Enqueue(*ev.Message)
	}
	return nil
}

// stale tells if a revocation is older than the record (Since). Slack's
// event_time has whole seconds, so an event in the same second as the
// record counts as new.
func (l *InboxListener) stale(ev Event, row core.InboxRow) bool {
	if l.cfg.Since.IsZero() {
		return false
	}
	at := ev.Time
	if at.IsZero() {
		at = row.ReceivedAt
	}
	return at.Before(l.cfg.Since.Truncate(time.Second))
}
