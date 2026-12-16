package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"
)

// The fakes below implement each port in memory. They keep the contract
// of the port (see coretest) and add the controls a test needs: rows to
// seed, errors to inject, and a way to read back what was written.

// FakeConversations is an in-memory Conversations.
type FakeConversations struct {
	identity string // the writer stamp

	mu     sync.Mutex
	byName map[string]string
	denied map[string]bool
	convs  map[string]*fakeConv
	lost   error              // the next Append stores, and answers this
	errs   map[string][]error // op → errors to answer, one per call
	seq    int
}

type fakeConv struct {
	rows   []fakeRow
	change chan struct{} // closed and replaced on every append
	// allowed are the kinds that Append takes; nil is no kind rules.
	allowed []string
}

type fakeRow struct {
	post Post
	bad  bool // a row that does not decode
}

// NewFakeConversations makes an empty tenant. identity is the writer
// stamp that Append puts on each row, as a statefs member does.
func NewFakeConversations(identity string) *FakeConversations {
	return &FakeConversations{
		identity: identity, byName: map[string]string{}, denied: map[string]bool{},
		convs: map[string]*fakeConv{}, errs: map[string][]error{},
	}
}

// Add makes a conversation and answers its id.
func (f *FakeConversations) Add(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	id := fmt.Sprintf("conv-%03d", f.seq)
	f.byName[name] = id
	f.convs[id] = &fakeConv{change: make(chan struct{})}
	return id
}

// Deny takes away the identity's access to a conversation (or gives it
// back).
func (f *FakeConversations) Deny(name string, denied bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.denied[name] = denied
}

// AllowKinds gives a conversation kind rules: Append takes only these kinds.
// With no kinds, the conversation has no rules again.
func (f *FakeConversations) AllowKinds(id string, kinds ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.convs[id].allowed = kinds
}

// Fail makes the next call of op (Resolve, Head, Scan, Append, Wait)
// answer err.
func (f *FakeConversations) Fail(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[op] = append(f.errs[op], err)
}

// LoseReply makes the next Append store its posts and answer err, as when the
// connection breaks before the answer arrives.
func (f *FakeConversations) LoseReply(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lost = err
}

// Junk appends a row that does not decode.
func (f *FakeConversations) Junk(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.push(id, fakeRow{bad: true})
}

// Seed appends posts as they are, with no writer stamp, as another
// writer would.
func (f *FakeConversations) Seed(id string, posts ...Post) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range posts {
		f.push(id, fakeRow{post: p})
	}
}

// Rows answers every post of a conversation, with its Position.
func (f *FakeConversations) Rows(id string) []Post {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Post
	for i, r := range f.convs[id].rows {
		if r.bad {
			continue
		}
		p := clonePost(r.post)
		p.Position = int64(i)
		out = append(out, p)
	}
	return out
}

// push appends a row and wakes the waiters. The caller holds mu.
func (f *FakeConversations) push(id string, r fakeRow) {
	c := f.convs[id]
	c.rows = append(c.rows, r)
	close(c.change)
	c.change = make(chan struct{})
}

// fail answers the injected error of op, if any. The caller holds mu.
func (f *FakeConversations) fail(op string) error {
	q := f.errs[op]
	if len(q) == 0 {
		return nil
	}
	f.errs[op] = q[1:]
	return q[0]
}

func clonePost(p Post) Post {
	p.CC = append([]string(nil), p.CC...)
	p.Tags = append([]string(nil), p.Tags...)
	if p.Content != nil {
		c := make(map[string]any, len(p.Content))
		for k, v := range p.Content {
			c[k] = v
		}
		p.Content = c
	}
	return p
}

// Resolve implements Conversations.
func (f *FakeConversations) Resolve(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Resolve"); err != nil {
		return "", err
	}
	id, ok := f.byName[name]
	if !ok {
		return "", ErrNotFound
	}
	if f.denied[name] {
		return "", ErrNoAccess
	}
	return id, nil
}

// ResolveID implements Conversations.
func (f *FakeConversations) ResolveID(_ context.Context, name, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Resolve"); err != nil {
		return "", err
	}
	var named string
	found := false
	for n, i := range f.byName {
		if i == id {
			named, found = n, true
		}
	}
	switch {
	case !found:
		return "", ErrNotFound
	case f.denied[named]:
		return "", ErrNoAccess
	case named != name:
		return "", ErrConversationMismatch
	}
	return id, nil
}

// IDOf answers the id of the conversation of a name ("" for none).
func (f *FakeConversations) IDOf(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.byName[name]
}

// conv answers a conversation. The caller holds mu.
func (f *FakeConversations) conv(id string) (*fakeConv, error) {
	c, ok := f.convs[id]
	if !ok {
		return nil, ErrNotFound
	}
	return c, nil
}

// Head implements Conversations.
func (f *FakeConversations) Head(_ context.Context, id string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Head"); err != nil {
		return 0, err
	}
	c, err := f.conv(id)
	if err != nil {
		return 0, err
	}
	return int64(len(c.rows)), nil
}

// Scan implements Conversations.
func (f *FakeConversations) Scan(_ context.Context, id string, from int64, max int) ([]Post, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Scan"); err != nil {
		return nil, err
	}
	c, err := f.conv(id)
	if err != nil {
		return nil, err
	}
	var out []Post
	for i := max0(from); i < int64(len(c.rows)) && len(out) < max; i++ {
		r := c.rows[i]
		if r.bad {
			continue
		}
		p := clonePost(r.post)
		p.Position = i
		out = append(out, p)
	}
	return out, nil
}

func max0(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}

// Append implements Conversations.
func (f *FakeConversations) Append(_ context.Context, id string, posts []Post) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Append"); err != nil {
		return 0, err
	}
	c, err := f.conv(id)
	if err != nil {
		return 0, err
	}
	for _, p := range posts {
		if err := CheckBridgePost(p); err != nil {
			return 0, err
		}
	}
	for _, p := range posts {
		if c.allowed != nil && !slices.Contains(c.allowed, p.Kind) {
			return 0, ErrKindNotAllowed
		}
	}
	first := int64(len(c.rows))
	for _, p := range posts {
		p = clonePost(p)
		p.By = f.identity
		f.push(id, fakeRow{post: p})
	}
	err, f.lost = f.lost, nil
	return first, err
}

// Wait implements Conversations.
func (f *FakeConversations) Wait(ctx context.Context, id string, from int64, d time.Duration) error {
	f.mu.Lock()
	if err := f.fail("Wait"); err != nil {
		f.mu.Unlock()
		return err
	}
	c, err := f.conv(id)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	if int64(len(c.rows)) > from {
		f.mu.Unlock()
		return nil
	}
	change := c.change
	f.mu.Unlock()

	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-change:
		return nil
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// FakeSlack is an in-memory Slack: one workspace, one bot, any number of
// channels and users.
type FakeSlack struct {
	mu       sync.Mutex
	updated  []Updated
	team     string
	bot      string
	channels map[string]Channel
	msgs     map[string][]Message // channel → messages in ts order
	users    map[string]string
	out      []OutMessage // what Post was given, in order
	postErrs []error
	errs     map[string][]error
	seq      int64
	base     int64 // seconds of the first ts
}

// NewFakeSlack makes a workspace with the team id "T1" and the bot user
// "UBOT". Its ts values count up from base (epoch seconds).
func NewFakeSlack(base time.Time) *FakeSlack {
	return &FakeSlack{
		team: "T1", bot: "UBOT", channels: map[string]Channel{},
		msgs: map[string][]Message{}, users: map[string]string{},
		errs: map[string][]error{}, base: base.Unix(),
	}
}

// AddChannel makes a channel.
func (f *FakeSlack) AddChannel(ch Channel) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.channels[ch.ID] = ch
}

// AddUser makes a user with a display name.
func (f *FakeSlack) AddUser(id, handle string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[id] = handle
}

// FailPost makes the next Post answer err.
func (f *FakeSlack) FailPost(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.postErrs = append(f.postErrs, err)
}

// Fail makes the next call of op (Channel, History, Replies, UserHandle,
// BotUser, Team) answer err.
func (f *FakeSlack) Fail(op string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[op] = append(f.errs[op], err)
}

func (f *FakeSlack) fail(op string) error {
	q := f.errs[op]
	if len(q) == 0 {
		return nil
	}
	f.errs[op] = q[1:]
	return q[0]
}

// nextTS answers a new ts. The caller holds mu.
func (f *FakeSlack) nextTS() string {
	f.seq++
	return fmt.Sprintf("%d.%06d", f.base+f.seq, f.seq)
}

// Say makes a user write a top-level message, and answers it.
func (f *FakeSlack) Say(channel, user, text string) Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.add(Message{Channel: channel, User: user, Text: text})
}

// Reply makes a user write in a thread, and answers the message.
func (f *FakeSlack) Reply(channel, root, user, text string) Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.add(Message{Channel: channel, ThreadTS: root, User: user, Text: text})
}

// Add stores a message as it is (a bot's, one with a subtype), giving it
// a ts when it has none. The caller picks Channel, User, Subtype and so
// on.
func (f *FakeSlack) Add(m Message) Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.add(m)
}

func (f *FakeSlack) add(m Message) Message {
	m.Team = f.team
	if m.TS == "" {
		m.TS = f.nextTS()
	}
	m.Permalink = "https://fake.slack.test/archives/" + m.Channel + "/p" + m.TS
	f.msgs[m.Channel] = append(f.msgs[m.Channel], m)
	return m
}

// Sent answers every message that Post accepted, in order.
func (f *FakeSlack) Sent() []OutMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]OutMessage(nil), f.out...)
}

// Delete removes a message, as a user does. Its replies stay.
func (f *FakeSlack) Delete(channel, ts string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := f.msgs[channel][:0:0]
	for _, m := range f.msgs[channel] {
		if m.TS != ts {
			kept = append(kept, m)
		}
	}
	f.msgs[channel] = kept
}

// Messages answers every message of a channel, replies included, in ts
// order.
func (f *FakeSlack) Messages(channel string) []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Message(nil), f.msgs[channel]...)
}

// Channel implements Slack.
func (f *FakeSlack) Channel(_ context.Context, id string) (Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Channel"); err != nil {
		return Channel{}, err
	}
	ch, ok := f.channels[id]
	if !ok {
		return Channel{}, ErrNotFound
	}
	return ch, nil
}

// Post implements Slack. The message is stored as the bot's own.
func (f *FakeSlack) Post(_ context.Context, m OutMessage) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.postErrs) > 0 {
		err := f.postErrs[0]
		f.postErrs = f.postErrs[1:]
		return "", err
	}
	if _, ok := f.channels[m.Channel]; !ok {
		return "", ErrNotFound
	}
	stored := f.add(Message{Channel: m.Channel, ThreadTS: m.ThreadTS, User: f.bot, BotID: "B1", Text: m.Fallback})
	f.out = append(f.out, m)
	return stored.TS, nil
}

// Update implements Slack.
func (f *FakeSlack) Update(_ context.Context, ts string, m OutMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Update"); err != nil {
		return err
	}
	f.updated = append(f.updated, Updated{TS: ts, OutMessage: m})
	return nil
}

// Updated is a message that Update replaced.
type Updated struct {
	TS string
	OutMessage
}

// Updates answers the messages that Update replaced, in order.
func (f *FakeSlack) Updates() []Updated {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Updated(nil), f.updated...)
}

// History implements Slack.
func (f *FakeSlack) History(_ context.Context, channel, after string, max int) ([]Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("History"); err != nil {
		return nil, err
	}
	if _, ok := f.channels[channel]; !ok {
		return nil, ErrNotFound
	}
	var out []Message
	for _, m := range f.msgs[channel] {
		top := m.ThreadTS == "" || m.ThreadTS == m.TS
		if top && (after == "" || TSAfter(m.TS, after)) {
			out = append(out, f.withReplies(m))
		}
	}
	sortByTS(out)
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

// withReplies sets a root's ReplyCount and LatestReply, as Slack's
// history does. The caller holds mu.
func (f *FakeSlack) withReplies(root Message) Message {
	for _, m := range f.msgs[root.Channel] {
		if m.ThreadTS == root.TS && m.TS != root.TS {
			root.ReplyCount++
			if TSAfter(m.TS, root.LatestReply) {
				root.LatestReply = m.TS
			}
		}
	}
	return root
}

// Replies implements Slack.
func (f *FakeSlack) Replies(_ context.Context, channel, threadTS, after string, max int) ([]Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Replies"); err != nil {
		return nil, err
	}
	if _, ok := f.channels[channel]; !ok {
		return nil, ErrNotFound
	}
	known := false // a thread is known by its root or by a reply
	var out []Message
	for _, m := range f.msgs[channel] {
		known = known || m.TS == threadTS || m.ThreadTS == threadTS
		if m.ThreadTS == threadTS && m.TS != threadTS && (after == "" || TSAfter(m.TS, after)) {
			out = append(out, m)
		}
	}
	if !known {
		return nil, ErrNotFound
	}
	sortByTS(out)
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

func sortByTS(ms []Message) {
	sort.SliceStable(ms, func(a, b int) bool { return TSAfter(ms[b].TS, ms[a].TS) })
}

// UserHandle implements Slack.
func (f *FakeSlack) UserHandle(_ context.Context, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("UserHandle"); err != nil {
		return "", err
	}
	h, ok := f.users[user]
	if !ok {
		return "", ErrNotFound
	}
	return h, nil
}

// BotUser implements Slack.
func (f *FakeSlack) BotUser(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("BotUser"); err != nil {
		return "", err
	}
	return f.bot, nil
}

// Team implements Slack.
func (f *FakeSlack) Team(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail("Team"); err != nil {
		return "", err
	}
	return f.team, nil
}

// FakeJournal is an in-memory Journal.
type FakeJournal struct {
	mu      sync.Mutex
	entries []JournalEntry
	fail    []error
}

// NewFakeJournal makes an empty journal.
func NewFakeJournal() *FakeJournal { return &FakeJournal{} }

// FailRecord makes the next Record answer err, and store nothing.
func (f *FakeJournal) FailRecord(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = append(f.fail, err)
}

// Entries answers every entry recorded so far.
func (f *FakeJournal) Entries() []JournalEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]JournalEntry(nil), f.entries...)
}

// Load implements Journal.
func (f *FakeJournal) Load(_ context.Context, each func(JournalEntry) error) error {
	f.mu.Lock()
	entries := append([]JournalEntry(nil), f.entries...)
	f.mu.Unlock()
	for _, e := range entries {
		if err := each(e); err != nil {
			return err
		}
	}
	return nil
}

// Record implements Journal.
func (f *FakeJournal) Record(_ context.Context, entries []JournalEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fail) > 0 {
		err := f.fail[0]
		f.fail = f.fail[1:]
		return err
	}
	f.entries = append(f.entries, entries...)
	return nil
}

// FakeEnroller is an Enroller with one valid URL.
type FakeEnroller struct {
	// Username is the identity that Enroll answers.
	Username string
	// URL is the one enrollment URL that works, once.
	URL string

	mu    sync.Mutex
	spent bool
	Keys  [][]byte
	Caps  [][]string
}

// Rearm makes url the one URL that works, once more.
func (f *FakeEnroller) Rearm(url string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.URL, f.spent = url, false
}

// Enroll implements Enroller.
func (f *FakeEnroller) Enroll(_ context.Context, enrollURL string, publicKey []byte, caps []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if enrollURL != f.URL || f.spent {
		return "", errors.New("the enrollment URL is not valid or was used")
	}
	f.spent = true
	f.Keys = append(f.Keys, publicKey)
	f.Caps = append(f.Caps, caps)
	return f.Username, nil
}

// FakeKeyStore is an in-memory KeyStore.
type FakeKeyStore struct {
	mu       sync.Mutex
	identity []byte
	set      bool
	// LoadErr and SaveErr, when set, are answered by the calls.
	LoadErr, SaveErr error
}

// Load implements KeyStore.
func (f *FakeKeyStore) Load(context.Context) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.LoadErr != nil {
		return nil, false, f.LoadErr
	}
	return append([]byte(nil), f.identity...), f.set, nil
}

// Save implements KeyStore.
func (f *FakeKeyStore) Save(_ context.Context, identity []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveErr != nil {
		return f.SaveErr
	}
	f.identity, f.set = append([]byte(nil), identity...), true
	return nil
}
