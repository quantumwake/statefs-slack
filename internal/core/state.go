package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// The bounds of SPEC §4.4 and S6.
const (
	// MaxPairs is the most pairs kept in memory.
	MaxPairs = 200000
	// PairWindow is how old a pair may be and still be kept.
	PairWindow = 30 * 24 * time.Hour
	// ThreadWindow is how old a thread may be for catch-up to read its
	// replies (SPEC §4.3).
	ThreadWindow = 7 * 24 * time.Hour
	// MaxJournalRows is the most journal rows LoadState reads. A journal
	// that is longer stops its own bridge with ErrJournalTooLarge, and
	// never fills the memory of a worker that other organizations share.
	MaxJournalRows = 500_000
)

// ErrJournalTooLarge: the journal has more rows than LoadState reads.
var ErrJournalTooLarge = errors.New("the journal has more rows than the bridge reads")

// State is the journal in memory: the cursors of every link and the pairs
// of the last 30 days, in two maps. Outbound and Inbound share one State.
// It is safe for concurrent use.
type State struct {
	maxPairs int
	window   time.Duration
	clock    Clock

	mu      sync.Mutex
	byEvent map[string]Pair   // event id → pair (the first row with the id)
	later   map[string]Pair   // event id → the newest later pair with it: reachable when the first one is evicted
	first   map[string]int64  // conversation and event id → position of the first row seen with it
	firsts  []string          // the keys of first, oldest first, for eviction
	byTS    map[string]Pair   // channel/ts → pair
	order   []Pair            // oldest first, for eviction
	out     map[string]int64  // link key → next position
	in      map[string]string // link key → last ts carried in
	floor   map[string]string // link key → nothing at or before this ts is carried in
	read    map[string]string // channel/root → the newest reply catch-up read (memory only)
	decided map[string]bool   // conversation\x00question → answered with a button
	hidden  map[string]string // link key → refused as private or shared; seen public up to this ts
	reshow  map[string]Reshow // channel/ts → a question whose message must be shown again
}

// Reshow is a question whose message in Slack must be shown again at the time
// At: the window of its approval ends then, or Slack did not take the last
// update. Tries counts the updates that failed.
type Reshow struct {
	Channel, TS, Question string
	At                    time.Time
	Tries                 int
}

// maxReshowTries is how often a message is updated that Slack does not take.
const maxReshowTries = 5

// setReshow keeps r, or forgets it when nothing is to be done: it has no time,
// or it failed too often (the message may be deleted).
func (s *State) setReshow(r Reshow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.At.IsZero() || r.Tries > maxReshowTries {
		delete(s.reshow, tsKey(r.Channel, r.TS))
		return
	}
	s.reshow[tsKey(r.Channel, r.TS)] = r
}

func (s *State) dropReshow(channel, ts string) { s.setReshow(Reshow{Channel: channel, TS: ts}) }

func (s *State) reshowTries(channel, ts string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reshow[tsKey(channel, ts)].Tries
}

// dueReshows answers what a channel must show again now.
func (s *State) dueReshows(channel string, now time.Time) []Reshow {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []Reshow
	for _, r := range s.reshow {
		if r.Channel == channel && !r.At.After(now) {
			due = append(due, r)
		}
	}
	return due
}

// NewState makes an empty State. maxPairs and window default to MaxPairs
// and PairWindow when zero.
func NewState(maxPairs int, window time.Duration, clock Clock) *State {
	if maxPairs <= 0 {
		maxPairs = MaxPairs
	}
	if window <= 0 {
		window = PairWindow
	}
	return &State{
		maxPairs: maxPairs, window: window, clock: clock,
		byEvent: map[string]Pair{}, first: map[string]int64{}, later: map[string]Pair{}, byTS: map[string]Pair{},
		out: map[string]int64{}, in: map[string]string{},
		floor: map[string]string{}, read: map[string]string{}, hidden: map[string]string{}, decided: map[string]bool{},
		reshow: map[string]Reshow{},
	}
}

// LoadState reads the journal once and keeps the last cursor of each link
// and the pairs inside the window, at most maxPairs of the newest. The rows
// stream through: a pair outside the window is dropped as it is read. It
// reads at most maxRows rows (MaxJournalRows when zero), and answers
// ErrJournalTooLarge after that.
func LoadState(ctx context.Context, j Journal, maxPairs int, window time.Duration, maxRows int, clock Clock) (*State, error) {
	if maxRows <= 0 {
		maxRows = MaxJournalRows
	}
	s := NewState(maxPairs, window, clock)
	rows := 0
	err := j.Load(ctx, func(e JournalEntry) error {
		if rows++; rows > maxRows {
			return fmt.Errorf("%w: it reads at most %d rows", ErrJournalTooLarge, maxRows)
		}
		s.apply(e)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load journal: %w", err)
	}
	return s, nil
}

// apply takes one journal row into the state.
func (s *State) apply(e JournalEntry) {
	switch e.Type {
	case EntryOut:
		s.out[linkKey(e.Conversation, e.Channel)] = e.Position
	case EntryIn:
		s.in[linkKey(e.Conversation, e.Channel)] = e.TS
	case EntryFloor:
		s.floor[linkKey(e.Conversation, e.Channel)] = e.TS
		delete(s.hidden, linkKey(e.Conversation, e.Channel))
	case EntryHidden:
		s.hidden[linkKey(e.Conversation, e.Channel)] = e.TS
	case EntryDecision:
		s.decided[decidedKey(e.ConversationID, e.EventID)] = true
		s.applyWindow(e)
	case EntryPair:
		s.Add(Pair{
			EventID: e.EventID, Conversation: e.Conversation, ConversationID: e.ConversationID, Channel: e.Channel,
			TS: e.TS, ThreadTS: e.ThreadTS, Thread: e.Thread, Dir: e.Dir, Session: e.Session, Position: e.Position,
		})
		if e.Dir == DirOut && e.Position != NoPosition {
			s.NoteFirst(e.Conversation, e.EventID, e.Position)
		}
	}
}

// applyWindow reads from a decision that its message can still have the
// button Revoke: until the approval ends, or because Slack did not take the
// revocation. A window that ended long ago was shown by the process before
// this one.
func (s *State) applyWindow(e JournalEntry) {
	r := Reshow{Channel: e.Channel, TS: e.TS, Question: e.EventID}
	if end := time.UnixMilli(e.Position); e.Position > 0 && s.clock.Now().Sub(end) < maxActionWindow() {
		r.At = end
		if e.Dir == DecisionRevoked {
			r.At = s.clock.Now()
		}
	}
	s.setReshow(r)
}

// reshowDecided makes the messages of a question in a channel be shown again,
// because the conversation holds a decision that they may not show: it was
// made on a message in another channel (at), or the process that made it
// stopped before it changed the message (known is false).
func (s *State) reshowDecided(channel, question, at string, known bool) {
	s.mu.Lock()
	pairs := []Pair{s.byEvent[question], s.later[question]}
	s.mu.Unlock()
	for _, p := range pairs {
		if p.Channel == channel && p.Dir == DirOut && (!known || p.TS != at) {
			s.setReshow(Reshow{Channel: channel, TS: p.TS, Question: question, At: s.clock.Now()})
		}
	}
}

func linkKey(conversation, channel string) string { return conversation + "\x00" + channel }

func tsKey(channel, ts string) string { return channel + "/" + ts }

// Add keeps a pair. A pair older than the window is not kept. When the
// maps are full, the oldest pair goes. A pair with no event id (a drop)
// is kept by its ts only.
func (s *State) Add(p Pair) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := TSTime(p.TS); t.IsZero() || s.clock.Now().Sub(t) > s.window {
		return
	}
	if _, dup := s.byTS[tsKey(p.Channel, p.TS)]; dup {
		return
	}
	// The first row with an id wins: a writer chooses the id of its own
	// post, so a later row with a known id must not take its place.
	if _, known := s.byEvent[p.EventID]; p.EventID != "" {
		if known {
			s.later[p.EventID] = p
		} else {
			s.byEvent[p.EventID] = p
		}
	}
	s.byTS[tsKey(p.Channel, p.TS)] = p
	s.order = append(s.order, p)
	for len(s.order) > s.maxPairs {
		old := s.order[0]
		s.order = s.order[1:]
		delete(s.byTS, tsKey(old.Channel, old.TS))
		delete(s.decided, decidedKey(old.ConversationID, old.EventID))
		if l, ok := s.later[old.EventID]; ok && l.TS == old.TS {
			delete(s.later, old.EventID)
		}
		if cur, ok := s.byEvent[old.EventID]; ok && old.EventID != "" && cur.TS == old.TS {
			delete(s.byEvent, old.EventID)
			if l, ok := s.later[old.EventID]; ok {
				s.byEvent[old.EventID] = l
				delete(s.later, old.EventID)
			}
		}
	}
}

// maxFirst bounds the ids whose first position is kept in memory.
const maxFirst = 200000

// NoteFirst keeps the position of the first row seen with an event id in a
// conversation, and answers where it is: the position of p itself when
// nobody was there before. A writer chooses the id of its own post, so a
// later row with a known id is a duplicate.
func (s *State) NoteFirst(conversation, eventID string, position int64) (first int64) {
	if eventID == "" {
		return position
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := conversation + "\x00" + eventID
	if at, ok := s.first[key]; ok {
		return min(at, position)
	}
	s.first[key] = position
	s.firsts = append(s.firsts, key)
	for len(s.firsts) > maxFirst {
		delete(s.first, s.firsts[0])
		s.firsts = s.firsts[1:]
	}
	return position
}

// FirstSeen answers the position of the first row seen with an event id in
// a conversation, in memory.
func (s *State) FirstSeen(conversation, eventID string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.first[conversation+"\x00"+eventID]
	return at, ok
}

// decidedKey is the key of an answer: a question is one row of one stored
// conversation (its id, not the name of a link: two names may hold one
// conversation), and a writer may use the same event id in two conversations.
func decidedKey(conversation, question string) string { return conversation + "\x00" + question }

// Decided tells if a question of this conversation was answered with a
// button. An entry that has no conversation (an old one) closes the id in
// every conversation: it never gives a yes, and never opens a question.
func (s *State) Decided(conversationID, question string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.decided[decidedKey(conversationID, question)] || s.decided[decidedKey("", question)]
}

// SetDecided remembers that a question of this conversation was answered.
func (s *State) SetDecided(conversationID, question string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decided[decidedKey(conversationID, question)] = true
}

// Pairs answers how many pairs are kept.
func (s *State) Pairs() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byTS)
}

// Root implements PairLookup.
func (s *State) Root(eventID string) (channel, ts string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byEvent[eventID]
	if !ok {
		return "", "", false
	}
	if p.ThreadTS != "" {
		return p.Channel, p.ThreadTS, true
	}
	return p.Channel, p.TS, true
}

// Post implements PairLookup.
func (s *State) Post(channel, ts string) (Pair, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.byTS[tsKey(channel, ts)]
	return p, ok
}

// Threads answers the messages of the link's channel that the journal
// paired within the thread window and that are top level: the threads
// whose replies catch-up reads. Oldest first.
func (s *State) Threads(l Link) []Pair {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Pair
	for _, p := range s.order {
		if p.Channel != l.Channel || p.ThreadTS != "" {
			continue
		}
		if t := TSTime(p.TS); s.clock.Now().Sub(t) > ThreadWindow {
			continue
		}
		out = append(out, p)
	}
	return out
}

// OutCursor answers the next conversation position to read for the link,
// and ok false before the link has run once.
func (s *State) OutCursor(l Link) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.out[l.Key()]
	return v, ok
}

// SetOutCursor remembers the cursor. Callers write the journal first.
func (s *State) SetOutCursor(l Link, pos int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out[l.Key()] = pos
}

// InCursor answers the ts of the last top-level message carried in, and
// ok false before the link has run once.
func (s *State) InCursor(l Link) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.in[l.Key()]
	return v, ok
}

// SetInCursor remembers the cursor. Callers write the journal first.
func (s *State) SetInCursor(l Link, ts string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.in[l.Key()] = ts
}

// InFloor answers the ts at or before which nothing is carried in for
// the link, and "" when it has none.
func (s *State) InFloor(l Link) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.floor[l.Key()]
}

// SetInFloor remembers the floor. Callers write the journal first.
func (s *State) SetInFloor(l Link, ts string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.floor[l.Key()] = ts
}

// Hidden answers how far the link's channel was seen public before it was
// refused as private or shared, and ok false when it is not hidden.
func (s *State) Hidden(l Link) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ts, ok := s.hidden[l.Key()]
	return ts, ok
}

// SetHidden remembers that the link is hidden. Callers write the journal
// first.
func (s *State) SetHidden(l Link, ts string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hidden[l.Key()] = ts
}

// Unhide forgets that the link is hidden. Callers write the floor row
// first.
func (s *State) Unhide(l Link) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.hidden, l.Key())
}

// ThreadRead answers the newest reply of a thread that catch-up read,
// "" when it has read none since the start. It is kept in memory only:
// after a restart, catch-up reads each recent thread with replies once.
func (s *State) ThreadRead(channel, root string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read[tsKey(channel, root)]
}

// SetThreadRead remembers how far catch-up read a thread. The threads
// older than the thread window are forgotten here, so the map stays
// bounded by the threads of the window.
func (s *State) SetThreadRead(channel, root, ts string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read[tsKey(channel, root)] = ts
	if len(s.read) <= s.maxPairs {
		return
	}
	now := s.clock.Now()
	for k := range s.read {
		_, r, _ := strings.Cut(k, "/")
		if now.Sub(TSTime(r)) > ThreadWindow {
			delete(s.read, k)
		}
	}
	if len(s.read) > s.maxPairs {
		// Still full: forget it all. It only saves calls; a forgotten
		// thread is read once more.
		clear(s.read)
	}
}
