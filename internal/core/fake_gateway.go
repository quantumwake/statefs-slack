package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"
)

// FakeOrgs is an in-memory Orgs.
type FakeOrgs struct {
	mu       sync.Mutex
	orgs     map[string]Org
	links    map[string][]LinkRecord
	watchers []*fakeWatcher
	gone     map[string]int // tenant → how many times its record was deleted
	// Err, when set, is answered by every call (a store that is down).
	Err error
}

// NewFakeOrgs makes an empty FakeOrgs.
func NewFakeOrgs() *FakeOrgs {
	return &FakeOrgs{orgs: map[string]Org{}, links: map[string][]LinkRecord{}, gone: map[string]int{}}
}

// fakeWatcher keeps the tenants that a Watch has not yet taken, so that no
// event is lost when the reader is slow.
type fakeWatcher struct {
	mu      sync.Mutex
	pending []string
	wake    chan struct{}
}

func (w *fakeWatcher) add(tenant string) {
	w.mu.Lock()
	if !slices.Contains(w.pending, tenant) {
		w.pending = append(w.pending, tenant)
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// notify tells every watcher; f.mu is held.
func (f *FakeOrgs) notify(tenant string) {
	for _, w := range f.watchers {
		w.add(tenant)
	}
}

// SetErr makes every call answer err (nil: none), safe while the store is
// in use.
func (f *FakeOrgs) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Err = err
}

// Put implements Orgs.
func (f *FakeOrgs) Put(_ context.Context, o Org) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	for t, other := range f.orgs {
		if t != o.Tenant && other.TeamID == o.TeamID {
			return ErrTeamTaken
		}
	}
	now := time.Now()
	if old, ok := f.orgs[o.Tenant]; ok {
		o.CreatedAt = old.CreatedAt
	} else {
		o.CreatedAt = now
	}
	o.UpdatedAt = now
	f.orgs[o.Tenant] = clone(o)
	f.notify(o.Tenant)
	return nil
}

func clone(o Org) Org {
	o.SealedBotToken = slices.Clone(o.SealedBotToken)
	o.SealedAppToken = slices.Clone(o.SealedAppToken)
	o.SealedIdentity = slices.Clone(o.SealedIdentity)
	return o
}

// Get implements Orgs.
func (f *FakeOrgs) Get(_ context.Context, tenant string) (Org, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return Org{}, f.Err
	}
	o, ok := f.orgs[tenant]
	if !ok {
		return Org{}, fmt.Errorf("organization %s: %w", tenant, ErrNotFound)
	}
	return clone(o), nil
}

// ByTeam implements Orgs.
func (f *FakeOrgs) ByTeam(_ context.Context, teamID string) (Org, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return Org{}, f.Err
	}
	for _, o := range f.orgs {
		if o.TeamID == teamID {
			return clone(o), nil
		}
	}
	return Org{}, fmt.Errorf("workspace %s: %w", teamID, ErrNotFound)
}

// SetStateIf implements Orgs.
func (f *FakeOrgs) SetStateIf(_ context.Context, tenant string, sealedBot, sealedApp, sealedIdentity []byte, state, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	o, ok := f.orgs[tenant]
	if !ok || !bytes.Equal(o.SealedBotToken, sealedBot) || !bytes.Equal(o.SealedAppToken, sealedApp) || !bytes.Equal(o.SealedIdentity, sealedIdentity) {
		return fmt.Errorf("organization %s with these tokens: %w", tenant, ErrNotFound)
	}
	o.State, o.Reason, o.UpdatedAt = state, reason, time.Now()
	f.orgs[tenant] = o
	f.notify(tenant)
	return nil
}

// Delete implements Orgs.
func (f *FakeOrgs) Delete(_ context.Context, tenant string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	if _, ok := f.orgs[tenant]; !ok {
		return nil
	}
	delete(f.orgs, tenant)
	delete(f.links, tenant)
	f.gone[tenant]++
	f.notify(tenant)
	return nil
}

// PutLink implements Orgs.
func (f *FakeOrgs) PutLink(_ context.Context, l LinkRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	if _, ok := f.orgs[l.Tenant]; !ok {
		return fmt.Errorf("organization %s: %w", l.Tenant, ErrNotFound)
	}
	links := f.links[l.Tenant]
	for _, other := range links {
		if other.Channel == l.Channel && other.Conversation != l.Conversation {
			return ErrChannelTaken
		}
	}
	if l.State == "" {
		l.State = LinkPending
	}
	l.Kinds = slices.Clone(l.Kinds)
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now()
	}
	i := slices.IndexFunc(links, func(x LinkRecord) bool { return x.Conversation == l.Conversation })
	if i >= 0 {
		l.CreatedAt = links[i].CreatedAt
		links[i] = l
	} else {
		links = append(links, l)
	}
	f.links[l.Tenant] = links
	f.notify(l.Tenant)
	return nil
}

// SetLinkState implements Orgs.
func (f *FakeOrgs) SetLinkState(_ context.Context, tenant, conversation, state, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	links := f.links[tenant]
	i := slices.IndexFunc(links, func(x LinkRecord) bool { return x.Conversation == conversation })
	if i < 0 {
		return fmt.Errorf("link %s: %w", conversation, ErrNotFound)
	}
	links[i].State, links[i].Reason = state, reason
	f.notify(tenant)
	return nil
}

// DeleteLink implements Orgs.
func (f *FakeOrgs) DeleteLink(_ context.Context, tenant, conversation string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	links := f.links[tenant]
	i := slices.IndexFunc(links, func(x LinkRecord) bool { return x.Conversation == conversation })
	if i < 0 {
		return nil
	}
	f.links[tenant] = slices.Delete(links, i, i+1)
	f.notify(tenant)
	return nil
}

// generation answers how many times the record of a tenant was deleted.
// FakePeople keeps it with each row, to drop the rows of an older record.
func (f *FakeOrgs) generation(tenant string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gone[tenant]
}

// Links implements Orgs.
func (f *FakeOrgs) Links(_ context.Context, tenant string) ([]LinkRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return nil, f.Err
	}
	out := slices.Clone(f.links[tenant])
	sort.Slice(out, func(i, j int) bool { return out[i].Conversation < out[j].Conversation })
	return out, nil
}

// All implements Orgs.
func (f *FakeOrgs) All(context.Context) ([]Org, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return nil, f.Err
	}
	out := make([]Org, 0, len(f.orgs))
	for _, o := range f.orgs {
		out = append(out, clone(o))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tenant < out[j].Tenant })
	return out, nil
}

// Watch implements Orgs.
func (f *FakeOrgs) Watch(ctx context.Context) (<-chan string, error) {
	f.mu.Lock()
	if f.Err != nil {
		defer f.mu.Unlock()
		return nil, f.Err
	}
	w := &fakeWatcher{wake: make(chan struct{}, 1)}
	f.watchers = append(f.watchers, w)
	f.mu.Unlock()

	out := make(chan string)
	go func() {
		defer close(out)
		for {
			w.mu.Lock()
			var next string
			have := len(w.pending) > 0
			if have {
				next, w.pending = w.pending[0], w.pending[1:]
			}
			w.mu.Unlock()
			if !have {
				select {
				case <-ctx.Done():
					return
				case <-w.wake:
				}
				continue
			}
			select {
			case out <- next:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// FakeSealer is a Sealer with a key ring. It hides the plain text,
// detects a change and binds the value to its tenant and field, which is
// all that its users rely on; it is not encryption. The first key id
// seals; every key id opens.
type FakeSealer struct {
	ids []string
}

// NewFakeSealer makes a FakeSealer. The first id is the key that seals.
func NewFakeSealer(ids ...string) *FakeSealer {
	if len(ids) == 0 {
		ids = []string{"k1"}
	}
	return &FakeSealer{ids: ids}
}

// fakeTag is hex, so it never holds the zero byte that separates the
// parts of a sealed value (a raw hash did, about 1 value in 36).
func fakeTag(id, tenant, field string, plain []byte) []byte {
	h := sha256.Sum256(append([]byte(id+"\x00"+tenant+"\x00"+field+"\x00"), plain...))
	return []byte(hex.EncodeToString(h[:8]))
}

// Seal implements Sealer.
func (f *FakeSealer) Seal(tenant, field string, plain []byte) ([]byte, error) {
	id := f.ids[0]
	body := make([]byte, len(plain))
	for i, b := range plain {
		body[i] = ^b
	}
	return bytes.Join([][]byte{[]byte("fake"), []byte(id), fakeTag(id, tenant, field, plain), body}, []byte{0}), nil
}

// Open implements Sealer.
func (f *FakeSealer) Open(tenant, field string, sealed []byte) ([]byte, error) {
	parts := bytes.SplitN(sealed, []byte{0}, 4)
	if len(parts) != 4 || string(parts[0]) != "fake" {
		return nil, errors.New("not a sealed value")
	}
	id := string(parts[1])
	if !slices.Contains(f.ids, id) {
		return nil, fmt.Errorf("no key %q to open it", id)
	}
	plain := make([]byte, len(parts[3]))
	for i, b := range parts[3] {
		plain[i] = ^b
	}
	if !bytes.Equal(fakeTag(id, tenant, field, plain), parts[2]) {
		return nil, errors.New("the sealed value was changed, or it is another tenant's or another field's")
	}
	return plain, nil
}

// FakeAdmins is an Admins that knows some bearers, and the members of
// their tenants.
type FakeAdmins struct {
	mu      sync.Mutex
	know    map[string]Principal
	members map[string][]Member // tenant id → its members
	// MembersErr, when set, is answered by Members.
	MembersErr error
}

// NewFakeAdmins makes a FakeAdmins that knows no bearer.
func NewFakeAdmins() *FakeAdmins {
	return &FakeAdmins{know: map[string]Principal{}, members: map[string][]Member{}}
}

// Allow makes bearer a token of p. A p that is not an admin with the
// manage capability is answered with ErrNotAdmin.
func (f *FakeAdmins) Allow(bearer string, p Principal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.know[bearer] = p
}

// Seat makes m a member of the tenant (by id).
func (f *FakeAdmins) Seat(tenant string, m Member) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.members[tenant] = append(f.members[tenant], m)
}

// Unseat removes the member username from the tenant (by id).
func (f *FakeAdmins) Unseat(tenant, username string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.members[tenant] = slices.DeleteFunc(f.members[tenant], func(m Member) bool { return m.Username == username })
}

// Verify implements Admins.
func (f *FakeAdmins) Verify(_ context.Context, bearer string) (Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verify(bearer)
}

func (f *FakeAdmins) verify(bearer string) (Principal, error) {
	p, ok := f.know[bearer]
	if !ok || bearer == "" {
		return Principal{}, ErrUnauthorized
	}
	if !p.IsAdmin || !slices.Contains(p.Caps, "manage") {
		return Principal{}, ErrNotAdmin
	}
	return p, nil
}

// Members implements Admins.
func (f *FakeAdmins) Members(_ context.Context, bearer string) ([]Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, err := f.verify(bearer)
	if err != nil {
		return nil, err
	}
	if f.MembersErr != nil {
		return nil, f.MembersErr
	}
	return append([]Member(nil), f.members[p.Tenant]...), nil
}

// FakeBridgeKey is a BridgeKey with a fixed public key. Its identity file
// is {"username": …}: it holds no private key.
type FakeBridgeKey struct {
	Key []byte
	// Err, when set, is answered by Identity.
	Err error
}

// NewFakeBridgeKey answers a FakeBridgeKey with 32 zero bytes, as the
// newKey function that Connect takes.
func NewFakeBridgeKey() (BridgeKey, error) { return &FakeBridgeKey{Key: make([]byte, 32)}, nil }

// PublicKey implements BridgeKey.
func (k *FakeBridgeKey) PublicKey() []byte { return k.Key }

// Identity implements BridgeKey.
func (k *FakeBridgeKey) Identity(username string) ([]byte, error) {
	switch {
	case k.Err != nil:
		return nil, k.Err
	case username == "":
		return nil, errors.New("an identity file needs a username")
	}
	return []byte(`{"username":"` + username + `"}`), nil
}

// FakeSlackCheck is a SlackCheck for one workspace.
type FakeSlackCheck struct {
	mu sync.Mutex
	// Bot and App are the tokens that Slack accepts.
	Bot, App string
	Team     TeamInfo
	Chans    []Channel
	// SocketOff makes Check answer ErrSocketModeOff.
	SocketOff bool
	// Err, when set, is answered by every call.
	Err error
}

// Check implements SlackCheck.
func (f *FakeSlackCheck) Check(_ context.Context, bot, app string) (TeamInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.Err != nil:
		return TeamInfo{}, f.Err
	case bot != f.Bot:
		return TeamInfo{}, ErrTokenInvalid
	case app != f.App:
		return TeamInfo{}, ErrTokenInvalid
	case f.SocketOff:
		return TeamInfo{}, ErrSocketModeOff
	}
	return f.Team, nil
}

// CheckBot implements SlackCheck.
func (f *FakeSlackCheck) CheckBot(_ context.Context, bot string) (TeamInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.Err != nil:
		return TeamInfo{}, f.Err
	case bot != f.Bot:
		return TeamInfo{}, ErrTokenInvalid
	}
	return f.Team, nil
}

// BotChannels implements SlackCheck.
func (f *FakeSlackCheck) BotChannels(_ context.Context, bot string) ([]Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.Err != nil:
		return nil, f.Err
	case bot != f.Bot:
		return nil, ErrTokenInvalid
	}
	var out []Channel
	for _, c := range f.Chans {
		if c.Member && !c.Archived && !c.IM && !c.MPIM {
			out = append(out, c)
		}
	}
	return out, nil
}

// Channel implements SlackCheck. As Slack does, it does not show a private
// channel that the bot is not in.
func (f *FakeSlackCheck) Channel(_ context.Context, bot, id string) (Channel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.Err != nil:
		return Channel{}, f.Err
	case bot != f.Bot:
		return Channel{}, ErrTokenInvalid
	}
	for _, c := range f.Chans {
		if c.ID == id && (c.Member || !c.Private) {
			return c, nil
		}
	}
	return Channel{}, ErrNotFound
}

// FakeRevoker is a KeyRevoker that records the identity files it was asked
// to revoke.
type FakeRevoker struct {
	mu sync.Mutex
	// Revoked holds the identity files, in order.
	Revoked [][]byte
	// Err, when set, is answered by Revoke.
	Err error
	// Bearer, when set, is the one token that may revoke; any other is
	// answered with ErrNotAdmin.
	Bearer string
}

// Held tells if the key of identity was not revoked.
func (f *FakeRevoker) Held(identity []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.Revoked {
		if bytes.Equal(r, identity) {
			return false
		}
	}
	return true
}

// Revoke implements KeyRevoker.
func (f *FakeRevoker) Revoke(_ context.Context, bearer string, identity []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.Err != nil:
		return f.Err
	case f.Bearer != "" && bearer != f.Bearer:
		return ErrNotAdmin
	}
	for _, r := range f.Revoked {
		if bytes.Equal(r, identity) {
			return nil // already gone
		}
	}
	f.Revoked = append(f.Revoked, append([]byte(nil), identity...))
	return nil
}

// FakeInstalls is an in-memory Installs.
type FakeInstalls struct {
	mu   sync.Mutex
	rows map[string]PendingInstall
	// Err, when set, is answered by every call.
	Err error
}

// NewFakeInstalls makes an empty FakeInstalls.
func NewFakeInstalls() *FakeInstalls { return &FakeInstalls{rows: map[string]PendingInstall{}} }

// Save implements Installs.
func (f *FakeInstalls) Save(_ context.Context, p PendingInstall) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	p.SealedEnrollURL = slices.Clone(p.SealedEnrollURL)
	p.SealedCode = slices.Clone(p.SealedCode)
	if p.Stage == "" {
		p.Stage = StageAllow
	}
	f.rows[p.StateHash] = p
	return nil
}

// Take implements Installs.
func (f *FakeInstalls) Take(_ context.Context, stage, stateHash string) (PendingInstall, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return PendingInstall{}, f.Err
	}
	p, ok := f.rows[stateHash]
	if !ok || p.Stage != stage {
		return PendingInstall{}, fmt.Errorf("install: %w", ErrNotFound)
	}
	delete(f.rows, stateHash)
	return p, nil
}

// Prune implements Installs.
func (f *FakeInstalls) Prune(_ context.Context, now time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return 0, f.Err
	}
	n := 0
	for h, p := range f.rows {
		if p.ExpiresAt.Before(now) {
			delete(f.rows, h)
			n++
		}
	}
	return n, nil
}

// Hashes answers the hashes of the pending installs: what a store holds.
func (f *FakeInstalls) Hashes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for h := range f.rows {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// FakeInbox is an in-memory Inbox.
type FakeInbox struct {
	mu   sync.Mutex
	rows []InboxRow
	seq  int64
	wake chan struct{}
	// Err, when set, is answered by every call.
	Err error
}

// NewFakeInbox makes an empty FakeInbox.
func NewFakeInbox() *FakeInbox { return &FakeInbox{wake: make(chan struct{})} }

// SetErr makes every call answer err (nil: none), safe while the inbox is
// in use.
func (f *FakeInbox) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Err = err
}

// Add implements Inbox.
func (f *FakeInbox) Add(_ context.Context, e InboxEvent) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return false, f.Err
	}
	for _, r := range f.rows {
		if r.EventID == e.EventID {
			return false, nil
		}
	}
	f.seq++
	e.Payload = slices.Clone(e.Payload)
	f.rows = append(f.rows, InboxRow{ID: f.seq, InboxEvent: e})
	close(f.wake)
	f.wake = make(chan struct{})
	return true, nil
}

// Next implements Inbox.
func (f *FakeInbox) Next(_ context.Context, tenant string, limit int) ([]InboxRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return nil, f.Err
	}
	var out []InboxRow
	for _, r := range f.rows {
		if r.Tenant == tenant && len(out) < limit {
			r.Payload = slices.Clone(r.Payload)
			out = append(out, r)
		}
	}
	return out, nil
}

// Done implements Inbox.
func (f *FakeInbox) Done(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	f.rows = slices.DeleteFunc(f.rows, func(r InboxRow) bool { return r.ID == id })
	return nil
}

// Drop implements Inbox.
func (f *FakeInbox) Drop(_ context.Context, cutoff time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return 0, f.Err
	}
	before := len(f.rows)
	f.rows = slices.DeleteFunc(f.rows, func(r InboxRow) bool { return r.ReceivedAt.Before(cutoff) })
	return before - len(f.rows), nil
}

// Clear implements Inbox.
func (f *FakeInbox) Clear(_ context.Context, tenant string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return 0, f.Err
	}
	before := len(f.rows)
	f.rows = slices.DeleteFunc(f.rows, func(r InboxRow) bool { return r.Tenant == tenant })
	return before - len(f.rows), nil
}

// Wait implements Inbox.
func (f *FakeInbox) Wait(ctx context.Context, _ string, d time.Duration) error {
	f.mu.Lock()
	wake := f.wake
	f.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-wake:
	case <-t.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// Len answers how many rows the inbox holds.
func (f *FakeInbox) Len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

// FakeSlackOAuth is a SlackOAuth for one Slack app. It checks the
// signature as Slack's scheme says, so a test can sign with Sign.
type FakeSlackOAuth struct {
	mu sync.Mutex
	// ClientID and Redirect are what AuthorizeURL puts in the address.
	ClientID, Redirect string
	// SigningSecret is the secret of the signature.
	SigningSecret string
	// Grants maps a code to what Exchange answers for it; a code is
	// accepted once.
	Grants map[string]OAuthGrant
	// Err, when set, is answered by Exchange.
	Err error
	// Exchanged holds the codes that Exchange was asked about, in order;
	// Revoked the tokens that Revoke was given. RevokeErr, when set, is
	// answered by Revoke.
	Exchanged, Revoked []string
	RevokeErr          error
}

// NewFakeSlackOAuth makes a FakeSlackOAuth with the signing secret.
func NewFakeSlackOAuth(signingSecret string) *FakeSlackOAuth {
	return &FakeSlackOAuth{ClientID: "1.2", Redirect: "https://gw.test/slack/oauth/callback", SigningSecret: signingSecret, Grants: map[string]OAuthGrant{}}
}

// AuthorizeURL implements SlackOAuth.
func (f *FakeSlackOAuth) AuthorizeURL(state string) string {
	return "https://slack.test/oauth/v2/authorize?client_id=" + f.ClientID + "&redirect_uri=" + f.Redirect + "&state=" + state
}

// Exchange implements SlackOAuth.
func (f *FakeSlackOAuth) Exchange(_ context.Context, code string) (OAuthGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Exchanged = append(f.Exchanged, code)
	if f.Err != nil {
		return OAuthGrant{}, f.Err
	}
	g, ok := f.Grants[code]
	if !ok {
		return OAuthGrant{}, fmt.Errorf("%w: invalid_code", ErrOAuthRefused)
	}
	delete(f.Grants, code)
	return g, nil
}

// Revoke implements SlackOAuth.
func (f *FakeSlackOAuth) Revoke(_ context.Context, botToken string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.RevokeErr != nil {
		return f.RevokeErr
	}
	if !slices.Contains(f.Revoked, botToken) {
		f.Revoked = append(f.Revoked, botToken)
	}
	return nil
}

// Sign answers the signature of a request body at timestamp, as Slack
// makes it with the fake's signing secret.
func (f *FakeSlackOAuth) Sign(body []byte, timestamp string) string {
	return SlackSignature(f.SigningSecret, timestamp, body)
}

// VerifyEvent implements SlackOAuth.
func (f *FakeSlackOAuth) VerifyEvent(body []byte, timestamp, signature string, now time.Time) error {
	return CheckSlackSignature(f.SigningSecret, body, timestamp, signature, now)
}

// SlackSignature answers Slack's v0 signature: v0= and the hex HMAC-SHA256
// of "v0:<timestamp>:<body>" under the signing secret.
func SlackSignature(secret, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("v0:" + timestamp + ":"))
	m.Write(body)
	return "v0=" + hex.EncodeToString(m.Sum(nil))
}

// SlackSignatureWindow is how far a request's timestamp may be from now.
const SlackSignatureWindow = 5 * time.Minute

// CheckSlackSignature checks a request's signature and timestamp (see
// SlackOAuth.VerifyEvent). An empty secret accepts nothing.
func CheckSlackSignature(secret string, body []byte, timestamp, signature string, now time.Time) error {
	sec, err := strconv.ParseInt(timestamp, 10, 64)
	if secret == "" || err != nil {
		return ErrBadSignature
	}
	if d := now.Sub(time.Unix(sec, 0)); d > SlackSignatureWindow || d < -SlackSignatureWindow {
		return fmt.Errorf("%w: the timestamp is too old or too new", ErrBadSignature)
	}
	if !hmac.Equal([]byte(SlackSignature(secret, timestamp, body)), []byte(signature)) {
		return ErrBadSignature
	}
	return nil
}

// compile-time checks: the fakes are the ports.
var (
	_ Installs   = (*FakeInstalls)(nil)
	_ Inbox      = (*FakeInbox)(nil)
	_ SlackOAuth = (*FakeSlackOAuth)(nil)
	_ Orgs       = (*FakeOrgs)(nil)
	_ Sealer     = (*FakeSealer)(nil)
	_ Admins     = (*FakeAdmins)(nil)
	_ SlackCheck = (*FakeSlackCheck)(nil)
	_ KeyRevoker = (*FakeRevoker)(nil)
)
