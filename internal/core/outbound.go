package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// OutboundConfig configures Outbound.
type OutboundConfig struct {
	// Identity is the bridge's own statefs identity: the writer stamp of
	// the rows it wrote (the echo rule, G4).
	Identity string
	// Kinds lists the post kinds that go out. Empty means TalkKinds; "all"
	// means every post kind. A link's own Kinds replaces it.
	Kinds []string
	// MaxBytes cuts the body of a message (default MarkdownBlockBytes).
	MaxBytes int
	// Batch is how many rows one scan reads (default 100).
	Batch int
	// Pace is the least time between two messages to one channel (default
	// one second, Slack's limit).
	Pace time.Duration
	// MaxRateRetries is how often one message waits for a 429 and goes
	// again before Pump gives up and answers the error (default 5).
	MaxRateRetries int
	// Buttons shows Approve and Refuse on a question that asks for an
	// approval. It is on only where Slack's clicks reach the gateway.
	Buttons func() bool
	State   *State
	Observe Observer
}

// Outbound mirrors posts of a conversation into its Slack channel (SPEC
// §4.2).
type Outbound struct {
	cfg   OutboundConfig
	conv  Conversations
	slack Slack
	jr    Journal
	clock Clock

	mu      sync.Mutex
	last    map[string]time.Time      // channel → when the last message went
	pending map[string][]JournalEntry // link key → rows of posts sent, not yet in the journal
}

// NewOutbound builds the use case.
func NewOutbound(cfg OutboundConfig, c Conversations, s Slack, j Journal, clock Clock) *Outbound {
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = MarkdownBlockBytes
	}
	if cfg.Batch <= 0 {
		cfg.Batch = 100
	}
	if cfg.Pace == 0 {
		cfg.Pace = time.Second
	}
	if cfg.MaxRateRetries <= 0 {
		cfg.MaxRateRetries = 5
	}
	return &Outbound{cfg: cfg, conv: c, slack: s, jr: j, clock: clock, last: map[string]time.Time{}, pending: map[string][]JournalEntry{}}
}

// wants tells if the kind goes out on this link.
func (o *Outbound) wants(l Link, kind string) bool {
	k := o.cfg.Kinds
	if len(l.Kinds) > 0 {
		k = l.Kinds
	}
	if len(k) == 0 {
		k = TalkKinds
	}
	if slices.Contains(k, "all") || slices.Contains(k, kind) {
		return true
	}
	// A link that takes questions takes each form of them.
	return IsAskKind(kind) && slices.Contains(k, kindQuestion)
}

// Pump does one pass for the link: it reads the conversation from the
// link's out cursor to the end, and posts each post to Slack, in order.
// It answers how many messages it sent. The cursor moves only after the
// journal holds the pair, so a failure leaves the cursor at the post that
// failed; Pump answers the error and the caller backs off (Backoff).
//
// A post that Slack took is paired in memory at once. When the journal
// write after it fails, the next Pump writes only the journal: the post
// is never sent again (SPEC S1).
//
// The first pass of a link only sets the cursor at the head of the
// conversation: history from before the first start is not copied (SPEC
// §4.1).
//
// A stop (the end of ctx) ends the pass at the next post, but not between a
// message and its journal row: see settle.
func (o *Outbound) Pump(ctx context.Context, l Link) (sent int, err error) {
	keep, cancel := settle(ctx)
	defer cancel()
	if err := o.flush(keep, l); err != nil {
		return 0, err
	}
	cursor, ok := o.cfg.State.OutCursor(l)
	if !ok {
		return 0, o.start(ctx, l)
	}

	for {
		posts, err := o.conv.Scan(ctx, l.ConversationID, cursor, o.cfg.Batch)
		if err != nil {
			return sent, fmt.Errorf("scan %s from %d: %w", l.Conversation, cursor, err)
		}
		if len(posts) == 0 {
			return sent, nil
		}

		for _, p := range posts {
			did, err := o.one(ctx, keep, l, p)
			if err != nil {
				o.advance(keep, l, p.Position) // the rows skipped before p
				return sent, err
			}
			if did {
				sent++
			}
			cursor = p.Position + 1
		}
		if err := o.advance(keep, l, cursor); err != nil {
			return sent, err
		}
	}
}

// start puts a new link's cursor at the head of its conversation.
func (o *Outbound) start(ctx context.Context, l Link) error {
	head, err := o.conv.Head(ctx, l.ConversationID)
	if err != nil {
		return fmt.Errorf("head of %s: %w", l.Conversation, err)
	}
	return o.record(ctx, l, head)
}

// advance writes the cursor when it moved past what the journal holds.
func (o *Outbound) advance(ctx context.Context, l Link, cursor int64) error {
	if cur, _ := o.cfg.State.OutCursor(l); cursor <= cur {
		return nil
	}
	return o.record(ctx, l, cursor)
}

// record writes the out cursor to the journal, then to the state.
func (o *Outbound) record(ctx context.Context, l Link, cursor int64) error {
	e := JournalEntry{Type: EntryOut, Conversation: l.Conversation, Channel: l.Channel, Position: cursor}
	if err := o.jr.Record(ctx, []JournalEntry{e}); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	o.cfg.State.SetOutCursor(l, cursor)
	return nil
}

// one handles one row. It answers true when a message went to Slack. keep is
// the context of settle, for what a stop must not cut.
func (o *Outbound) one(ctx, keep context.Context, l Link, p Post) (bool, error) {
	own := IsOwnRow(p, o.cfg.Identity)
	// A later row with a known id is a duplicate: the id is the writer's
	// choice. Every row is noted, also one that is never shown.
	first := o.cfg.State.NoteFirst(l.Conversation, p.EventID, p.Position) == p.Position
	if own && postInfo(p, "decision") != "" {
		// Also when the journal lost it: a question has one answer.
		o.cfg.State.reshowDecided(l.Channel, p.ReplyTo, postInfo(p, "ts"), o.cfg.State.Decided(l.ConversationID, p.ReplyTo))
		o.cfg.State.SetDecided(l.ConversationID, p.ReplyTo)
	}
	if own || !o.wants(l, p.Kind) {
		o.cfg.Observe.tell(l, ObsSkipped)
		return false, nil
	}
	m, ok := Render(p, l, o.cfg.State, o.cfg.MaxBytes)
	if !ok {
		o.cfg.Observe.tell(l, ObsSkipped)
		return false, nil
	}
	if o.cfg.Buttons == nil || !o.cfg.Buttons() {
		m.Buttons = ""
	}
	if m.Buttons != "" {
		if first {
			var err error
			if first, err = IsFirstRow(ctx, o.conv, o.cfg.State, l, p); err != nil {
				return false, err
			}
		}
		if !first {
			m.Buttons = ""
			m.Context += " · no buttons: an earlier post has the same id"
		}
	}
	// The context line (the stage, the outcome and who the post is for)
	// goes to Slack too.
	if LooksSecret(p.Text) || LooksSecret(contextLine(p)) || LooksSecret(m.Action) {
		o.cfg.Observe.tell(l, ObsSecret)
		return false, nil
	}

	ts, dropped, err := o.send(ctx, keep, l, m)
	if err != nil {
		return false, fmt.Errorf("post %s to %s: %w", p.EventID, l.Channel, err)
	}
	if dropped {
		// Slack refused it twice: log it, count it and go on. No pair.
		o.cfg.Observe.tell(l, ObsRejected)
		return false, o.recordSent(keep, l, JournalEntry{Type: EntryOut, Conversation: l.Conversation, Channel: l.Channel, Position: p.Position + 1})
	}

	pair := Pair{
		EventID: p.EventID, Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel,
		TS: ts, ThreadTS: m.ThreadTS, Thread: p.Thread, Dir: DirOut, Position: p.Position,
	}
	if IsSessionID(p.Session) {
		pair.Session = p.Session
	}
	o.cfg.State.Add(pair)
	o.cfg.Observe.tell(l, ObsSent)
	err = o.recordSent(keep, l,
		pairEntry(pair),
		JournalEntry{Type: EntryOut, Conversation: l.Conversation, Channel: l.Channel, Position: p.Position + 1},
	)
	return true, err
}

// recordSent keeps the journal rows of a message that Slack has, and
// writes them with the cursor. When the write fails they stay, and the
// next Pump writes them before it reads: the message is not sent again.
func (o *Outbound) recordSent(ctx context.Context, l Link, entries ...JournalEntry) error {
	o.mu.Lock()
	o.pending[l.Key()] = append(o.pending[l.Key()], entries...)
	o.mu.Unlock()
	return o.flush(ctx, l)
}

// flush writes the link's rows that wait, then moves the cursor in
// memory to the newest out row among them.
func (o *Outbound) flush(ctx context.Context, l Link) error {
	o.mu.Lock()
	rows := slices.Clone(o.pending[l.Key()])
	o.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	if err := o.jr.Record(ctx, rows); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	o.mu.Lock()
	rest := o.pending[l.Key()][min(len(rows), len(o.pending[l.Key()])):]
	if len(rest) == 0 {
		delete(o.pending, l.Key())
	} else {
		o.pending[l.Key()] = slices.Clone(rest)
	}
	o.mu.Unlock()
	for _, e := range rows {
		if cur, _ := o.cfg.State.OutCursor(l); e.Type == EntryOut && e.Position > cur {
			o.cfg.State.SetOutCursor(l, e.Position)
		}
	}
	return nil
}

// settleFor is how long after a stop a pass may still finish its post and its
// journal rows. It is less than the StopTimeout of the Supervisor and the
// grace period of Kubernetes (30 s each).
const settleFor = 20 * time.Second

// settle answers a context that ends settleFor after ctx ends, and has no
// deadline before that. A bridge stops each time that a link changes, and the
// next one reads the journal only: a message with no row would go out again,
// and a post that was left out could go out with the new kinds of the link.
func settle(ctx context.Context) (context.Context, context.CancelFunc) {
	keep, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-time.After(settleFor):
			cancel()
		case <-keep.Done():
		}
	})
	return keep, func() { stop(); cancel() }
}

// send posts one message. A 429 waits for Retry-After and posts the same
// message again. A message Slack refuses for good is sent once more as
// plain text; when that fails too, send answers dropped.
func (o *Outbound) send(ctx, keep context.Context, l Link, m OutMessage) (ts string, dropped bool, err error) {
	plain := false
	limited := 0
	for {
		if err := o.pace(ctx, m.Channel); err != nil {
			return "", false, err
		}
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		ts, err := o.slack.Post(keep, m)
		o.mark(m.Channel)
		switch {
		case err == nil:
			return ts, false, nil
		case errors.Is(err, ErrRateLimited):
			limited++
			if limited > o.cfg.MaxRateRetries {
				return "", false, err
			}
			o.cfg.Observe.tell(l, ObsRateLimited)
			if err := o.clock.Sleep(ctx, RetryAfter(err, time.Second)); err != nil {
				return "", false, err
			}
		case errors.Is(err, ErrRejected) && !plain:
			plain = true
			m = OutMessage{
				Channel: m.Channel, ThreadTS: m.ThreadTS, Username: m.Username,
				IconEmoji: m.IconEmoji, Fallback: cutBytes(m.Fallback, FallbackBytes, ""),
			}
		case errors.Is(err, ErrRejected):
			return "", true, nil
		default:
			return "", false, err
		}
	}
}

// pace waits until the channel may take another message.
func (o *Outbound) pace(ctx context.Context, channel string) error {
	o.mu.Lock()
	last, seen := o.last[channel]
	o.mu.Unlock()
	if !seen {
		return nil
	}
	wait := o.cfg.Pace - o.clock.Now().Sub(last)
	if wait <= 0 {
		return nil
	}
	return o.clock.Sleep(ctx, wait)
}

// mark notes that a message went to the channel now.
func (o *Outbound) mark(channel string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.last[channel] = o.clock.Now()
}
