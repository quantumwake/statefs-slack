package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Result is what HandleMessage did with a message.
type Result int

// The results of HandleMessage.
const (
	// ResultCarried: the message became a post.
	ResultCarried Result = iota
	// ResultIgnored: a bot's message, a subtype that v1 skips, or no link.
	ResultIgnored
	// ResultDuplicate: the journal already pairs the message.
	ResultDuplicate
	// ResultDropped: the user is over the per-minute limit.
	ResultDropped
)

// InboundConfig configures Inbound.
type InboundConfig struct {
	// Identity is the bridge's own statefs identity, as in OutboundConfig:
	// the writer stamp of its rows.
	Identity string
	// PerUserPerMinute is the most messages one Slack user may send into
	// one link in a minute (default 20).
	PerUserPerMinute int
	// MaxBytes cuts the text of a post (default 16 KiB).
	MaxBytes int
	// QueueSize bounds the in queue of each link (default 1000).
	QueueSize int
	// HandleTTL is how long a user's handle is cached (default 1 hour).
	HandleTTL time.Duration
	// MaxHandles bounds the handle cache (default 10,000).
	MaxHandles int
	// MaxRateKeys bounds the per-user rate windows (default 10,000).
	MaxRateKeys int
	// PageSize is how many messages one replies call asks for (default
	// 200).
	PageSize int
	// HistoryMax is how many top-level messages one history call asks
	// for (default 5,000). The Slack adapter reads Slack's pages of 200
	// until it has them, so a pass over n new messages costs about n/200
	// Web API calls.
	HistoryMax int
	// ThreadSweep is how often catch-up reads history from the oldest
	// recent thread root, to learn of replies that the listener missed in
	// threads older than the in cursor (default 1 hour). The first pass of
	// a run and the pass after a full queue always do.
	ThreadSweep time.Duration
	State       *State
	Observe     Observer
	// Address decides who a message is addressed to (SPEC-0005 §3). nil:
	// no message is ever addressed to anyone, as before SPEC-0005.
	Address *Addresser
	// Whisper answers the writer of a message in private. nil: nobody is
	// answered.
	Whisper Whisperer
}

// MessageSink is what a driving adapter, the Socket Mode listener, calls
// to hand over a message it heard: the interface that the use case
// Inbound implements. It is not a port that an adapter implements, so it
// has no fake: the use case is the other side.
//
// Enqueue never blocks and does no I/O, so the listener can ack the
// envelope within the 3 seconds Slack allows. It answers false when the
// message was not queued (no running link has the channel, or the queue
// is full; a full queue makes the next Drain read history).
type MessageSink interface {
	Enqueue(m Message) bool
}

var _ MessageSink = (*Inbound)(nil)

// Inbound mirrors the messages of a Slack channel into the conversation
// of its link (SPEC §4.3).
//
// Drain (the live queue) and CatchUp (history) run apart, so a catch-up
// that waits for Slack never holds the queue back. They meet only in
// HandleMessage, which handles one message of a link at a time.
type Inbound struct {
	cfg   InboundConfig
	conv  Conversations
	slack Slack
	jr    Journal
	clock Clock

	mu       sync.Mutex
	links    map[string]Link // channel → link
	queues   map[string]*inQueue
	locks    map[string]*sync.Mutex  // channel → held while one message is handled, and while its rows are written
	pending  map[string][]pendingRow // channel → rows of appends done, not yet in the journal
	rowSeq   uint64                  // the id of the last pending row
	swept    map[string]time.Time    // channel → when the last thread sweep began
	sweep    map[string]bool         // channel → the next pass sweeps (a full queue lost events)
	rates    map[string][]time.Time  // channel/user → Slack times of the messages carried
	handles  map[string]handleEntry
	hOrder   []string // handle cache keys, oldest first
	bot      string
	asks     map[string]*askProgress // id of a question → how far it got
	deciding map[string]deciding     // conversation\x00question → a decision that is not stored for certain
}

// pendingRow is a journal row that waits to be written. Its id tells it
// from every other row, so a write removes the rows it wrote and no
// others.
type pendingRow struct {
	id uint64
	e  JournalEntry
}

type handleEntry struct {
	handle string
	at     time.Time
}

// inQueue is the in queue of one link.
type inQueue struct {
	msgs    []Message
	wake    chan struct{} // a message was queued
	catchUp chan struct{} // the queue was full: catch-up reads history now
}

// NewInbound builds the use case.
func NewInbound(cfg InboundConfig, c Conversations, s Slack, j Journal, clock Clock) *Inbound {
	if cfg.PerUserPerMinute <= 0 {
		cfg.PerUserPerMinute = 20
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 16 << 10
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 1000
	}
	if cfg.HandleTTL <= 0 {
		cfg.HandleTTL = time.Hour
	}
	if cfg.MaxHandles <= 0 {
		cfg.MaxHandles = 10000
	}
	if cfg.MaxRateKeys <= 0 {
		cfg.MaxRateKeys = 10000
	}
	if cfg.PageSize <= 0 {
		cfg.PageSize = 200
	}
	if cfg.HistoryMax <= 0 {
		cfg.HistoryMax = 5000
	}
	if cfg.ThreadSweep <= 0 {
		cfg.ThreadSweep = time.Hour
	}
	return &Inbound{
		cfg: cfg, conv: c, slack: s, jr: j, clock: clock,
		links: map[string]Link{}, queues: map[string]*inQueue{}, locks: map[string]*sync.Mutex{},
		pending: map[string][]pendingRow{}, rates: map[string][]time.Time{}, handles: map[string]handleEntry{},
		swept: map[string]time.Time{}, sweep: map[string]bool{}, asks: map[string]*askProgress{}, deciding: map[string]deciding{},
	}
}

// Attach makes the link take messages: Enqueue and HandleMessage accept
// its channel from now on. The first catch-up pass after it sweeps the
// threads.
func (i *Inbound) Attach(l Link) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.links[l.Channel] = l
	i.sweep[l.Channel] = true
	if _, ok := i.queues[l.Channel]; !ok {
		i.queues[l.Channel] = &inQueue{wake: make(chan struct{}, 1), catchUp: make(chan struct{}, 1)}
	}
	if _, ok := i.locks[l.Channel]; !ok {
		i.locks[l.Channel] = &sync.Mutex{}
	}
}

// Detach stops the link: its queue goes. Journal rows that wait to be
// written stay, and are written when the link runs again.
func (i *Inbound) Detach(channel string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.links, channel)
	delete(i.queues, channel)
}

// Wake answers a channel that gets a value whenever a message was queued
// for the link.
func (i *Inbound) Wake(l Link) <-chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	q, ok := i.queues[l.Channel]
	if !ok {
		return nil
	}
	return q.wake
}

// CatchUpWake answers a channel that gets a value when the link's queue
// was full: the events it refused are read from history by the next
// CatchUp, which the caller runs at once.
func (i *Inbound) CatchUpWake(l Link) <-chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	q, ok := i.queues[l.Channel]
	if !ok {
		return nil
	}
	return q.catchUp
}

// Enqueue puts a message on its link's queue, for Drain. It never blocks
// and never does I/O, so the Socket Mode listener can ack the envelope
// at once. It answers false when the message was not queued: no running
// link has the channel, or the queue is full. A full queue wakes
// catch-up, which reads history (SPEC §4.3).
func (i *Inbound) Enqueue(m Message) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	l, ok := i.links[m.Channel]
	if !ok {
		return false
	}
	q := i.queues[m.Channel]
	if len(q.msgs) >= i.cfg.QueueSize {
		i.cfg.Observe.tell(l, ObsQueueFull)
		i.sweep[m.Channel] = true // a refused reply may be in an old thread
		poke(q.catchUp)
		return false
	}
	q.msgs = append(q.msgs, m)
	poke(q.wake)
	return true
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Queued answers how many messages wait on the link's queue.
func (i *Inbound) Queued(l Link) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	if q, ok := i.queues[l.Channel]; ok {
		return len(q.msgs)
	}
	return 0
}

// Drain handles the queued messages of the link, in order. A message
// that fails stays at the head of the queue: Drain answers the error and
// the caller backs off, then calls Drain again. Drain never reads
// history: a full queue wakes CatchUp instead (CatchUpWake).
func (i *Inbound) Drain(ctx context.Context, l Link) (int, error) {
	if err := i.flushLink(ctx, l); err != nil {
		return 0, err
	}
	n := 0
	for {
		m, ok := i.head(l)
		if !ok {
			return n, nil
		}
		if _, err := i.HandleMessage(ctx, m); err != nil {
			return n, err
		}
		i.pop(l)
		n++
	}
}

func (i *Inbound) head(l Link) (Message, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	q, ok := i.queues[l.Channel]
	if !ok || len(q.msgs) == 0 {
		return Message{}, false
	}
	return q.msgs[0], true
}

func (i *Inbound) pop(l Link) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if q, ok := i.queues[l.Channel]; ok && len(q.msgs) > 0 {
		q.msgs = q.msgs[1:]
	}
}

// record keeps journal rows of a side effect that is done (an append),
// and writes them. When the write fails the rows stay, and the next
// HandleMessage, Drain or CatchUp of the link writes them before
// anything else; the append is never done again (SPEC S2). The caller
// holds the link's lock.
func (i *Inbound) record(ctx context.Context, l Link, entries ...JournalEntry) error {
	i.mu.Lock()
	for _, e := range entries {
		i.rowSeq++
		i.pending[l.Channel] = append(i.pending[l.Channel], pendingRow{id: i.rowSeq, e: e})
	}
	i.mu.Unlock()
	return i.flush(ctx, l)
}

// lockOf answers the lock of a channel, made when it has none.
func (i *Inbound) lockOf(channel string) *sync.Mutex {
	i.mu.Lock()
	defer i.mu.Unlock()
	lock, ok := i.locks[channel]
	if !ok {
		lock = &sync.Mutex{}
		i.locks[channel] = lock
	}
	return lock
}

// flushLink writes the link's journal rows that wait, under the link's
// lock: one writer of the rows at a time.
func (i *Inbound) flushLink(ctx context.Context, l Link) error {
	lock := i.lockOf(l.Channel)
	lock.Lock()
	defer lock.Unlock()
	return i.flush(ctx, l)
}

// flush writes the link's journal rows that wait. The caller holds the
// link's lock, so no other flush runs beside it. The rows it wrote are
// removed by their ids, never by their count: a row added meanwhile
// stays until it is written.
func (i *Inbound) flush(ctx context.Context, l Link) error {
	i.mu.Lock()
	rows := slices.Clone(i.pending[l.Channel])
	i.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	entries := make([]JournalEntry, len(rows))
	for k, r := range rows {
		entries[k] = r.e
	}
	if err := i.jr.Record(ctx, entries); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	last := rows[len(rows)-1].id
	i.mu.Lock()
	defer i.mu.Unlock()
	rest := slices.DeleteFunc(i.pending[l.Channel], func(r pendingRow) bool { return r.id <= last })
	if len(rest) == 0 {
		delete(i.pending, l.Channel)
		return nil
	}
	i.pending[l.Channel] = rest
	return nil
}

// skippedSubtype tells if v1 skips a message of this subtype: only plain
// messages, thread broadcasts and file shares are carried (SPEC §4.3).
// A delete is handled before this is asked.
func skippedSubtype(s string) bool {
	return s != "" && s != "thread_broadcast" && s != "file_share"
}

// linkOf answers the running link of a channel and its handling lock.
func (i *Inbound) linkOf(channel string) (Link, *sync.Mutex, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	l, ok := i.links[channel]
	return l, i.locks[channel], ok
}

// HandleMessage carries one Slack message into its conversation: the
// steps of SPEC §4.3. An error means nothing is lost: the caller tries
// the same message again. A message whose append is done is paired in
// memory at once, so a retry only writes the journal and never appends
// it again.
//
// It writes the pair and leaves the in cursor alone. Only CatchUp moves
// the cursor, because a live event can arrive ahead of an older message
// that the listener lost, and a cursor that had passed the older message
// would never read it.
func (i *Inbound) HandleMessage(ctx context.Context, m Message) (Result, error) {
	l, lock, ok := i.linkOf(m.Channel)
	if !ok {
		i.cfg.Observe.tell(Link{Channel: m.Channel}, ObsOutOfLink)
		return ResultIgnored, nil
	}
	lock.Lock()
	defer lock.Unlock()
	if err := i.flush(ctx, l); err != nil {
		return ResultIgnored, err
	}

	if m.Subtype == "message_deleted" {
		return i.withdraw(ctx, l, m)
	}

	bot, err := i.botUser(ctx)
	if err != nil {
		return ResultIgnored, err
	}
	if m.BotID != "" || m.User == "" || m.User == bot || skippedSubtype(m.Subtype) {
		i.cfg.Observe.tell(l, ObsIgnored)
		return ResultIgnored, nil
	}
	if floor := i.cfg.State.InFloor(l); floor != "" && !TSAfter(m.TS, floor) {
		// Written while the channel was not public (SPEC §4.1).
		i.cfg.Observe.tell(l, ObsIgnored)
		return ResultIgnored, nil
	}
	if _, dup := i.cfg.State.Post(m.Channel, m.TS); dup {
		i.cfg.Observe.tell(l, ObsIgnored)
		return ResultDuplicate, nil
	}
	if i.over(m) {
		return i.drop(ctx, l, m)
	}

	handle, err := i.handle(ctx, m.User, true)
	if err != nil {
		return ResultIgnored, err
	}
	p := Translate(m, l, handle, i.cfg.State, i.cfg.MaxBytes)
	addr, err := i.cfg.Address.Find(ctx, l, m, bot, i.cfg.State)
	if err != nil {
		return ResultIgnored, fmt.Errorf("address: %w", err)
	}
	p = addr.put(p)

	_, err = i.append(ctx, l, p)
	if errors.Is(err, ErrKindNotAllowed) {
		i.whisper(ctx, m, noteKindNotAllowed)
		return i.drop(ctx, l, m)
	}
	if err != nil {
		return ResultIgnored, fmt.Errorf("append to %s: %w", l.Conversation, err)
	}

	thread, _ := p.Content["slack"].(map[string]any)["thread"].(string)
	pair := Pair{
		EventID: p.EventID, Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel,
		TS: m.TS, Thread: thread, Dir: DirIn, Session: addr.To,
	}
	if IsReply(m) {
		pair.ThreadTS = m.ThreadTS
	}
	i.cfg.State.Add(pair)
	i.spend(m)
	i.cfg.Observe.tell(l, ObsCarried)
	if addr.To != "" {
		i.cfg.Observe.tell(l, ObsAddressed)
	}
	err = i.record(ctx, l, pairEntry(pair))
	i.whisper(ctx, m, addr.Note)
	return ResultCarried, err
}

// whisperWindow is how old a message may be and still get a private
// answer: catch-up of old messages answers nobody.
const whisperWindow = 5 * time.Minute

// whisper answers the writer of a message in private. It is a courtesy: the
// message is carried whatever happens here, so an error is dropped.
func (i *Inbound) whisper(ctx context.Context, m Message, note string) {
	if note == "" || i.cfg.Whisper == nil || i.clock.Now().Sub(i.msgTime(m)) > whisperWindow {
		return
	}
	thread := ""
	if IsReply(m) {
		thread = m.ThreadTS
	}
	_ = i.cfg.Whisper.Whisper(ctx, m.Channel, thread, m.User, note)
}

// pairEntry is the journal row of a pair.
func pairEntry(p Pair) JournalEntry {
	return JournalEntry{
		Type: EntryPair, Conversation: p.Conversation, ConversationID: p.ConversationID, Channel: p.Channel, EventID: p.EventID,
		TS: p.TS, ThreadTS: p.ThreadTS, Thread: p.Thread, Dir: p.Dir, Session: p.Session, Position: p.Position,
	}
}

// noteKindNotAllowed is the private answer to a person whose message or click
// the kind rules of the conversation refused (SPEC-0008 §4).
const noteKindNotAllowed = "This channel does not allow this action, so nothing was sent to statefs. Ask an admin to check the kinds that the Slack gateway may write here."

// noteWithdrawalNotAllowed is the same for a message that the person deleted
// in Slack.
const noteWithdrawalNotAllowed = "You deleted a message, and this channel does not allow the gateway to say so in statefs. The text stays in statefs. Ask an admin to check the kinds that the Slack gateway may write here."

// append writes one post, and answers the post that is stored. A try that
// failed may be stored all the same, when only the reply was lost. So before
// it answers ErrKindNotAllowed, which says that nothing is stored, it looks
// for a row of the bridge with the same event id: that row is the answer.
func (i *Inbound) append(ctx context.Context, l Link, p Post) (Post, error) {
	_, err := i.conv.Append(ctx, l.ConversationID, []Post{p})
	if !errors.Is(err, ErrKindNotAllowed) {
		return p, err
	}
	head, herr := i.conv.Head(ctx, l.ConversationID)
	if herr != nil {
		return p, fmt.Errorf("look for a post that may be stored: %w", herr)
	}
	for from := max(0, head-ScanBack); from < head; {
		rows, serr := i.conv.Scan(ctx, l.ConversationID, from, 500)
		if serr != nil {
			return p, fmt.Errorf("look for a post that may be stored: %w", serr)
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			if r.EventID == p.EventID && IsOwnRow(r, i.cfg.Identity) {
				return r, nil
			}
			from = r.Position + 1
		}
	}
	return p, err
}

// drop drops a message over the per-user limit, or one that the kind rules
// refused, for good: its place is paired as a drop, in memory and in the
// journal, so no catch-up reads it again, before or after a restart (SPEC
// §4.3).
func (i *Inbound) drop(ctx context.Context, l Link, m Message) (Result, error) {
	pair := Pair{Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, TS: m.TS, Dir: DirDrop}
	if IsReply(m) {
		pair.ThreadTS = m.ThreadTS
	}
	i.cfg.State.Add(pair)
	i.cfg.Observe.tell(l, ObsDropped)
	return ResultDropped, i.record(ctx, l, pairEntry(pair))
}

// withdraw handles the delete of a Slack message (SPEC §4.3.1). When the
// deleted message is one the bridge carried in, it appends a post that
// withdraws it. The delete event's own place is paired, so a repeat
// delivery is a duplicate. A delete of any other message (the bridge's
// own, one it never carried) is ignored.
func (i *Inbound) withdraw(ctx context.Context, l Link, m Message) (Result, error) {
	if _, dup := i.cfg.State.Post(m.Channel, m.TS); dup {
		i.cfg.Observe.tell(l, ObsIgnored)
		return ResultDuplicate, nil
	}
	target, ok := i.cfg.State.Post(m.Channel, m.DeletedTS)
	if !ok || target.Dir != DirIn {
		i.cfg.Observe.tell(l, ObsIgnored)
		return ResultIgnored, nil
	}

	// The name of the deleted message's author. A withdrawal must not wait
	// on Slack: when the name cannot be had, the user id shows.
	name, err := i.handle(ctx, m.User, true)
	if err != nil {
		name = ""
	}
	p := Withdrawal(m, target.EventID, name)
	_, err = i.append(ctx, l, p)
	if errors.Is(err, ErrKindNotAllowed) {
		i.whisper(ctx, m, noteWithdrawalNotAllowed)
		return i.drop(ctx, l, m)
	}
	if err != nil {
		return ResultIgnored, fmt.Errorf("append to %s: %w", l.Conversation, err)
	}
	pair := Pair{EventID: p.EventID, Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, TS: m.TS, Dir: DirIn}
	i.cfg.State.Add(pair)
	i.cfg.Observe.tell(l, ObsWithdrawn)
	return ResultCarried, i.record(ctx, l, pairEntry(pair))
}

// botUser answers the bot's user id. It asks Slack once and keeps the
// answer.
func (i *Inbound) botUser(ctx context.Context) (string, error) {
	i.mu.Lock()
	bot := i.bot
	i.mu.Unlock()
	if bot != "" {
		return bot, nil
	}
	bot, err := i.slack.BotUser(ctx)
	if err != nil {
		return "", fmt.Errorf("bot user: %w", err)
	}
	i.mu.Lock()
	i.bot = bot
	i.mu.Unlock()
	return bot, nil
}

// msgTime is the Slack time of a message, or now when its ts is not one.
func (i *Inbound) msgTime(m Message) time.Time {
	if t := TSTime(m.TS); !t.IsZero() {
		return t
	}
	return i.clock.Now()
}

// over tells if the user already sent PerUserPerMinute carried messages
// into the link in the minute up to this message, by the messages' own
// Slack times: a catch-up of old messages counts them as they were sent,
// not as they are read (SPEC §4.3). It spends nothing.
func (i *Inbound) over(m Message) bool {
	t := i.msgTime(m)
	key := m.Channel + "/" + m.User
	i.mu.Lock()
	defer i.mu.Unlock()
	n := 0
	for _, s := range i.rates[key] {
		if t.Sub(s) < time.Minute && !s.After(t) {
			n++
		}
	}
	return n >= i.cfg.PerUserPerMinute
}

// spend counts a carried message in its user's window. Only an append
// that worked spends: a message that fails and is tried again is not
// held back by its own tries. Times more than a minute older than the
// newest are dropped.
func (i *Inbound) spend(m Message) {
	t := i.msgTime(m)
	key := m.Channel + "/" + m.User
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, known := i.rates[key]; !known && len(i.rates) >= i.cfg.MaxRateKeys {
		i.sweepRates(i.clock.Now())
	}
	newest := t
	for _, s := range i.rates[key] {
		if s.After(newest) {
			newest = s
		}
	}
	kept := slices.DeleteFunc(i.rates[key], func(s time.Time) bool { return newest.Sub(s) >= time.Minute })
	i.rates[key] = append(kept, t)
}

// sweepRates drops the windows whose newest message is more than a minute
// before now, and when none is, one window of any user. The caller holds
// mu.
func (i *Inbound) sweepRates(now time.Time) {
	for k, ts := range i.rates {
		if len(ts) == 0 || now.Sub(slices.MaxFunc(ts, func(a, b time.Time) int { return a.Compare(b) })) >= time.Minute {
			delete(i.rates, k)
		}
	}
	if len(i.rates) < i.cfg.MaxRateKeys {
		return
	}
	for k := range i.rates {
		delete(i.rates, k)
		return
	}
}

// handle answers the name of a Slack user, from the cache or from Slack.
// A user that Slack does not know shows as its id when idFallback is set.
func (i *Inbound) handle(ctx context.Context, user string, idFallback bool) (string, error) {
	now := i.clock.Now()
	i.mu.Lock()
	e, ok := i.handles[user]
	i.mu.Unlock()
	if ok && now.Sub(e.at) < i.cfg.HandleTTL {
		return e.handle, nil
	}

	h, err := i.slack.UserHandle(ctx, user)
	if errors.Is(err, ErrNotFound) && idFallback {
		h, err = user, nil
	}
	if err != nil {
		return "", fmt.Errorf("handle of %s: %w", user, err)
	}
	i.remember(user, h, now)
	return h, nil
}

// remember keeps a handle, and drops the oldest when the cache is full.
func (i *Inbound) remember(user, handle string, now time.Time) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if _, ok := i.handles[user]; !ok {
		i.hOrder = append(i.hOrder, user)
	}
	i.handles[user] = handleEntry{handle: handle, at: now}
	for len(i.hOrder) > i.cfg.MaxHandles {
		delete(i.handles, i.hOrder[0])
		i.hOrder = i.hOrder[1:]
	}
}

// SkipToNow puts the link's in cursor and its floor at the present, in
// the journal and then in memory: nothing written in the channel up to
// now is carried, top-level or in a thread. Resume calls it when a link
// runs again after the channel was private or shared (SPEC §4.1).
func (i *Inbound) SkipToNow(ctx context.Context, l Link) error {
	ts := TSOf(i.clock.Now())
	if err := i.jr.Record(ctx, []JournalEntry{
		{Type: EntryIn, Conversation: l.Conversation, Channel: l.Channel, TS: ts},
		{Type: EntryFloor, Conversation: l.Conversation, Channel: l.Channel, TS: ts},
	}); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	i.cfg.State.SetInCursor(l, ts)
	i.cfg.State.SetInFloor(l, ts)
	i.cfg.State.Unhide(l)
	return nil
}

// Hide records that the link was refused because its channel is private
// or shared (SPEC §4.1). publicUntil is when the last check that passed
// began: up to then the channel was public. Zero means no check passed
// in this run, and then the in cursor is used. The journal keeps it, so
// a restart while the link is refused still skips the refused time. A
// link that is already hidden keeps its first time.
func (i *Inbound) Hide(ctx context.Context, l Link, publicUntil time.Time) error {
	if _, hidden := i.cfg.State.Hidden(l); hidden {
		return nil
	}
	ts := i.inCursor(l)
	if !publicUntil.IsZero() {
		ts = TSOf(publicUntil)
	}
	e := JournalEntry{Type: EntryHidden, Conversation: l.Conversation, Channel: l.Channel, TS: ts}
	if err := i.jr.Record(ctx, []JournalEntry{e}); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	i.cfg.State.SetHidden(l, ts)
	return nil
}

// Resume runs before the loops of a link start. When the link was
// hidden (Hide), it first carries what was written while the channel was
// still public and not carried yet: a catch-up pass up to the time Hide
// recorded, threads included. Then it skips the rest (SkipToNow). It
// answers whether the link was hidden. A link that was not hidden is left
// alone.
func (i *Inbound) Resume(ctx context.Context, l Link) (bool, error) {
	until, hidden := i.cfg.State.Hidden(l)
	if !hidden {
		return false, nil
	}
	if _, ran := i.cfg.State.InCursor(l); ran && until != "" {
		if _, err := i.catchUp(ctx, l, until, true); err != nil {
			return true, err
		}
	}
	return true, i.SkipToNow(ctx, l)
}

// threadRead is one thread that a catch-up pass read replies of.
type threadRead struct {
	root    string
	through string // the newest reply it has read once the pass is done
	last    string // the newest reply this pass read, "" when none
}

// CatchUp reads what the link missed in Slack and carries it in: the
// top-level messages after the in cursor, and the new replies of the
// recent threads, all in the order of their ts. What was carried before
// is skipped by HandleMessage. It answers how many messages it carried.
//
// A pass reads history from the in cursor. Its new roots carry
// reply_count and latest_reply, so their new replies are read too. A
// thread sweep reads history from the oldest thread root paired in the
// last 7 days instead, to learn of replies that the listener missed in
// older threads: the first pass of a run (Attach), the pass after a full
// queue, and a pass ThreadSweep after the last sweep. So a pass that
// finds n new messages costs about n/200 history calls, not a re-read of
// the week. A thread is read with conversations.replies only when
// history says it has a reply newer than the last one catch-up read of
// it, and only from that reply on. A 429 waits for Retry-After and asks
// again, at the same call.
//
// A link that has never run only sets its in cursor to the present: the
// history from before the first start is not copied (SPEC §4.1).
func (i *Inbound) CatchUp(ctx context.Context, l Link) (int, error) {
	return i.catchUp(ctx, l, "", false)
}

// sweepDue tells if this pass sweeps the threads, and forgets a request
// for one: a pass that fails asks for it again (sweepAgain).
func (i *Inbound) sweepDue(l Link) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	due := i.sweep[l.Channel] || i.clock.Now().Sub(i.swept[l.Channel]) >= i.cfg.ThreadSweep
	delete(i.sweep, l.Channel)
	return due
}

func (i *Inbound) sweepAgain(l Link) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.sweep[l.Channel] = true
}

func (i *Inbound) markSwept(l Link, at time.Time) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.swept[l.Channel] = at
}

// catchUp is CatchUp. until bounds the pass: no message after it is
// carried, and the cursor does not pass it ("" is no bound). force makes
// the pass sweep the threads.
func (i *Inbound) catchUp(ctx context.Context, l Link, until string, force bool) (int, error) {
	cursor, ok := i.cfg.State.InCursor(l)
	if !ok {
		e := JournalEntry{Type: EntryIn, Conversation: l.Conversation, Channel: l.Channel, TS: TSOf(i.clock.Now())}
		if err := i.jr.Record(ctx, []JournalEntry{e}); err != nil {
			return 0, fmt.Errorf("journal: %w", err)
		}
		i.cfg.State.SetInCursor(l, e.TS)
		return 0, nil
	}
	if err := i.flushLink(ctx, l); err != nil {
		return 0, err
	}

	began := i.clock.Now()
	sweep := i.sweepDue(l) || force
	n, err := i.pass(ctx, l, cursor, until, sweep)
	switch {
	case err != nil && sweep:
		i.sweepAgain(l)
	case err == nil && sweep:
		i.markSwept(l, began)
	}
	return n, err
}

// inBound tells if a message is inside the bound of a pass.
func inBound(m Message, until string) bool { return until == "" || !TSAfter(m.TS, until) }

// pass is one catch-up pass from the cursor; see catchUp.
func (i *Inbound) pass(ctx context.Context, l Link, cursor, until string, sweep bool) (int, error) {
	from := cursor
	if roots := i.cfg.State.Threads(l); sweep && len(roots) > 0 && !TSAfter(roots[0].TS, from) {
		from = tsBefore(roots[0].TS)
	}
	scan, err := i.history(ctx, l, from)
	if err != nil {
		return 0, err
	}
	var top []Message
	for _, m := range scan {
		if TSAfter(m.TS, cursor) && inBound(m, until) {
			top = append(top, m)
		}
	}

	all := slices.Clone(top)
	floor := i.cfg.State.InFloor(l)
	var reads []threadRead
	for _, root := range scan {
		if !inBound(root, until) {
			continue
		}
		after, read := i.newReplies(l, root, cursor, floor)
		if !read {
			continue
		}
		replies, err := i.replies(ctx, l, root.TS, after)
		if errors.Is(err, ErrNotFound) {
			continue // the root was deleted: its thread is gone
		}
		if err != nil {
			return 0, err
		}
		replies = slices.DeleteFunc(replies, func(m Message) bool { return !inBound(m, until) })
		tr := threadRead{root: root.TS, through: latest(after, root.LatestReply)}
		if len(replies) > 0 {
			tr.last = replies[len(replies)-1].TS
			tr.through = latest(tr.through, tr.last)
		}
		reads = append(reads, tr)
		all = append(all, replies...)
	}
	sort.SliceStable(all, func(a, b int) bool { return TSAfter(all[b].TS, all[a].TS) })

	n := 0
	for _, m := range all {
		res, err := i.HandleMessage(ctx, m)
		if err != nil {
			i.markRead(l, reads, m.TS)
			return n, err
		}
		if res == ResultCarried {
			n++
		}
	}
	i.markRead(l, reads, "")

	// Messages that were skipped or dropped moved no cursor: do it now, so
	// the next pass does not read them again.
	if len(top) > 0 {
		last := top[len(top)-1].TS
		if TSAfter(last, i.inCursor(l)) {
			e := JournalEntry{Type: EntryIn, Conversation: l.Conversation, Channel: l.Channel, TS: last}
			if err := i.jr.Record(ctx, []JournalEntry{e}); err != nil {
				return n, fmt.Errorf("journal: %w", err)
			}
			i.cfg.State.SetInCursor(l, last)
		}
	}
	i.cfg.Observe.tell(l, ObsCatchUp)
	return n, nil
}

// newReplies tells if catch-up reads the replies of a top-level message,
// and from which ts. It reads a thread whose root is new (after the in
// cursor) or paired, and recent (the thread window), when history says
// it has a reply newer than what catch-up read of it and than the floor.
func (i *Inbound) newReplies(l Link, root Message, cursor, floor string) (after string, read bool) {
	if root.ReplyCount == 0 && root.LatestReply == "" {
		return "", false
	}
	if i.clock.Now().Sub(TSTime(root.TS)) > ThreadWindow {
		return "", false
	}
	if _, paired := i.cfg.State.Post(l.Channel, root.TS); !paired && !TSAfter(root.TS, cursor) {
		return "", false
	}
	after = latest(i.cfg.State.ThreadRead(l.Channel, root.TS), floor)
	if root.LatestReply != "" && !TSAfter(root.LatestReply, after) {
		return "", false
	}
	return after, true
}

// markRead remembers how far each thread was read. When the pass stopped
// at a message (stop is its ts), only the threads whose replies all came
// before it are marked.
func (i *Inbound) markRead(l Link, reads []threadRead, stop string) {
	for _, r := range reads {
		switch {
		case stop == "":
			i.cfg.State.SetThreadRead(l.Channel, r.root, r.through)
		case r.last == "" || TSAfter(stop, r.last):
			i.cfg.State.SetThreadRead(l.Channel, r.root, latest(i.cfg.State.ThreadRead(l.Channel, r.root), r.last))
		}
	}
}

// inCursor answers the in cursor of the link, "" before it has one.
func (i *Inbound) inCursor(l Link) string {
	ts, _ := i.cfg.State.InCursor(l)
	return ts
}

// latest answers the later of two ts ("" is before every ts).
func latest(a, b string) string {
	if TSAfter(b, a) {
		return b
	}
	return a
}

// tsBefore answers the ts one microsecond before ts, so that a read
// "after" it includes ts itself.
func tsBefore(ts string) string {
	sec, micro, ok := splitTS(ts)
	if !ok || (sec == 0 && micro == 0) {
		return ""
	}
	if micro == 0 {
		return strconv.FormatInt(sec-1, 10) + ".999999"
	}
	return strconv.FormatInt(sec, 10) + "." + pad6(micro-1)
}

// call runs one Slack read, and while Slack answers 429, waits for
// Retry-After and runs it again.
func (i *Inbound) call(ctx context.Context, l Link, f func() error) error {
	for {
		err := f()
		if !errors.Is(err, ErrRateLimited) {
			return err
		}
		i.cfg.Observe.tell(l, ObsInRateLimited)
		if err := i.clock.Sleep(ctx, RetryAfter(err, time.Second)); err != nil {
			return err
		}
	}
}

// history reads every top-level message after ts, oldest first, at most
// HistoryMax in one call.
func (i *Inbound) history(ctx context.Context, l Link, after string) ([]Message, error) {
	var out []Message
	for {
		var page []Message
		err := i.call(ctx, l, func() (err error) {
			page, err = i.slack.History(ctx, l.Channel, after, i.cfg.HistoryMax)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("history of %s: %w", l.Channel, err)
		}
		out = append(out, page...)
		if len(page) < i.cfg.HistoryMax {
			return out, nil
		}
		after = page[len(page)-1].TS
	}
}

// replies reads every reply of one thread after ts, oldest first.
func (i *Inbound) replies(ctx context.Context, l Link, root, after string) ([]Message, error) {
	var out []Message
	for {
		var page []Message
		err := i.call(ctx, l, func() (err error) {
			page, err = i.slack.Replies(ctx, l.Channel, root, after, i.cfg.PageSize)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("replies of %s in %s: %w", root, l.Channel, err)
		}
		out = append(out, page...)
		if len(page) < i.cfg.PageSize {
			return out, nil
		}
		after = page[len(page)-1].TS
	}
}
