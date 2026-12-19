package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// FakePeople is an in-memory People, next to the FakeOrgs that holds the
// organizations and the links.
type FakePeople struct {
	orgs *FakeOrgs

	mu     sync.Mutex
	people []Person
	talk   map[string]fakeTalk // tenant, conversation and permission → the setting
	lists  map[string]fakeList // tenant and conversation → the agents of the link
	codes  map[string]ConnectCode
	err    error
	gen    map[string]int // tenant → the generation of its record that the rows are of
}

type fakeTalk struct {
	link LinkRecord // the pair that the setting is for
	s    TalkSettings
}

// fakeList is the agents of a link: they belong to the pair of a
// conversation and a channel, not to a permission.
type fakeList struct {
	link   LinkRecord
	agents []Agent
}

// NewFakePeople makes an empty FakePeople.
func NewFakePeople(orgs *FakeOrgs) *FakePeople {
	return &FakePeople{orgs: orgs, talk: map[string]fakeTalk{}, lists: map[string]fakeList{}, codes: map[string]ConnectCode{}, gen: map[string]int{}}
}

// SetErr makes every call answer err (nil: none).
func (f *FakePeople) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// prune drops what went with its organization or its link, as a database
// does with a cascade. The caller holds mu.
func (f *FakePeople) prune(ctx context.Context) {
	gone := func(tenant string) bool { return f.orgs.generation(tenant) != f.gen[tenant] }
	f.people = slices.DeleteFunc(f.people, func(p Person) bool { return gone(p.Tenant) })
	for h, c := range f.codes {
		if gone(c.Tenant) {
			delete(f.codes, h)
		}
	}
	f.orgs.mu.Lock()
	f.gen = maps.Clone(f.orgs.gone)
	f.orgs.mu.Unlock()
	for k, t := range f.talk {
		if l, ok := f.linkOf(ctx, t.link.Tenant, t.link.Conversation); !ok || l.ConversationID != t.link.ConversationID || l.Channel != t.link.Channel || !l.CreatedAt.Equal(t.link.CreatedAt) {
			delete(f.talk, k)
		}
	}
	for k, t := range f.lists {
		if l, ok := f.linkOf(ctx, t.link.Tenant, t.link.Conversation); !ok || l.ConversationID != t.link.ConversationID || l.Channel != t.link.Channel || !l.CreatedAt.Equal(t.link.CreatedAt) {
			delete(f.lists, k)
		}
	}
}

func (f *FakePeople) linkOf(ctx context.Context, tenant, conversation string) (LinkRecord, bool) {
	links, _ := f.orgs.Links(ctx, tenant)
	for _, l := range links {
		if l.Conversation == conversation {
			return l, true
		}
	}
	return LinkRecord{}, false
}

// PutPerson implements People.
func (f *FakePeople) PutPerson(ctx context.Context, p Person) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.prune(ctx)
	if _, err := f.orgs.Get(ctx, p.Tenant); err != nil {
		return err
	}
	for _, o := range f.people {
		if o.Tenant == p.Tenant && o.Team == p.Team && o.Member == p.Member && o.SlackUser != p.SlackUser {
			return ErrPersonTaken
		}
	}
	f.people = slices.DeleteFunc(f.people, func(o Person) bool {
		return o.Tenant == p.Tenant && o.Team == p.Team && o.SlackUser == p.SlackUser
	})
	f.people = append(f.people, p)
	for k, t := range f.talk {
		if t.link.Tenant != p.Tenant {
			continue
		}
		for i, s := range t.s.People {
			if s.SlackUser == p.SlackUser && s.Member == "" {
				f.talk[k].s.People[i].Member = p.Member
			}
		}
	}
	return nil
}

// Person implements People.
func (f *FakePeople) Person(ctx context.Context, tenant, team, slackUser string) (Person, error) {
	people, err := f.PeopleOf(ctx, tenant, team)
	if err != nil {
		return Person{}, err
	}
	for _, p := range people {
		if p.SlackUser == slackUser {
			return p, nil
		}
	}
	return Person{}, fmt.Errorf("person: %w", ErrNotFound)
}

// PeopleOf implements People.
func (f *FakePeople) PeopleOf(ctx context.Context, tenant, team string) ([]Person, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	f.prune(ctx)
	var out []Person
	for _, p := range f.people {
		if p.Tenant == tenant && p.Team == team {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(x, y Person) int { return strings.Compare(x.SlackUser, y.SlackUser) })
	return out, nil
}

// DeletePerson implements People.
func (f *FakePeople) DeletePerson(_ context.Context, tenant, team, slackUser, member string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.people = slices.DeleteFunc(f.people, func(p Person) bool {
		return p.Tenant == tenant && p.Team == team && p.SlackUser == slackUser && (member == "" || p.Member == member)
	})
	return nil
}

func permKey(tenant, conversation, perm string) string {
	return linkKey(tenant, conversation) + "\x00" + perm
}

// Permission implements People.
func (f *FakePeople) Permission(ctx context.Context, tenant, conversation, perm string) (TalkSettings, error) {
	if !IsPermission(perm) {
		return TalkSettings{}, fmt.Errorf("%w: no permission %q", ErrBadInput, perm)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return TalkSettings{}, f.err
	}
	f.prune(ctx)
	if _, ok := f.linkOf(ctx, tenant, conversation); !ok {
		return TalkSettings{}, fmt.Errorf("link %s: %w", conversation, ErrNotFound)
	}
	t, ok := f.talk[permKey(tenant, conversation, perm)]
	if !ok {
		return TalkSettings{Mode: TalkNobody}, nil
	}
	t.s.People = slices.Clone(t.s.People)
	return t.s, nil
}

// SetPermissions implements People.
func (f *FakePeople) SetPermissions(ctx context.Context, tenant, team, conversation string, next map[string]TalkSettings) error {
	people, err := f.PeopleOf(ctx, tenant, team)
	if err != nil {
		return err
	}
	connected := map[string]string{}
	for _, p := range people {
		connected[p.SlackUser] = p.Member
	}
	merged := map[string]TalkSettings{}
	for perm, s := range next {
		old, err := f.Permission(ctx, tenant, conversation, perm)
		if err != nil {
			return err
		}
		if merged[perm], err = MergeTalk(old, s, connected); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l, _ := f.linkOf(ctx, tenant, conversation)
	for perm, s := range merged {
		k := permKey(tenant, conversation, perm)
		f.talk[k] = fakeTalk{link: l, s: s}
	}
	return nil
}

// PutAgents implements People.
func (f *FakePeople) PutAgents(ctx context.Context, tenant, conversation string, agents []Agent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.prune(ctx)
	if l, ok := f.linkOf(ctx, tenant, conversation); ok {
		f.lists[linkKey(tenant, conversation)] = fakeList{link: l, agents: slices.Clone(agents)}
	}
	return nil
}

// AgentsOf implements People.
func (f *FakePeople) AgentsOf(ctx context.Context, tenant, conversation string) ([]Agent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	f.prune(ctx)
	return slices.Clone(f.lists[linkKey(tenant, conversation)].agents), nil
}

// SaveCode implements People.
func (f *FakePeople) SaveCode(ctx context.Context, c ConnectCode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.prune(ctx)
	if _, err := f.orgs.Get(ctx, c.Tenant); err != nil {
		return err
	}
	for h, o := range f.codes {
		if o.Tenant == c.Tenant && o.Team == c.Team && o.SlackUser == c.SlackUser {
			delete(f.codes, h)
		}
	}
	f.codes[c.CodeHash] = c
	return nil
}

// Code implements People.
func (f *FakePeople) Code(ctx context.Context, hash string) (ConnectCode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.code(ctx, hash)
}

func (f *FakePeople) code(ctx context.Context, hash string) (ConnectCode, error) {
	if f.err != nil {
		return ConnectCode{}, f.err
	}
	f.prune(ctx)
	c, ok := f.codes[hash]
	if !ok {
		return ConnectCode{}, fmt.Errorf("connect code: %w", ErrNotFound)
	}
	return c, nil
}

// TakeCode implements People.
func (f *FakePeople) TakeCode(ctx context.Context, hash string) (ConnectCode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.code(ctx, hash)
	if err == nil {
		delete(f.codes, hash)
	}
	return c, err
}

// PruneCodes implements People.
func (f *FakePeople) PruneCodes(_ context.Context, now time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	n := 0
	for h, c := range f.codes {
		if c.ExpiresAt.Before(now) {
			delete(f.codes, h)
			n++
		}
	}
	return n, nil
}

// Person implements MemberCheck: the person of a bearer that Allow knows,
// when they hold read and are seated as a person.
func (f *FakeAdmins) Person(_ context.Context, bearer string) (Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.know[bearer]
	switch {
	case !ok || bearer == "":
		return Principal{}, ErrUnauthorized
	case !slices.Contains(p.Caps, "read"):
		return Principal{}, ErrNotPerson
	case f.MembersErr != nil:
		return Principal{}, f.MembersErr
	}
	if !slices.ContainsFunc(f.members[p.Tenant], func(m Member) bool { return m.Username == p.Username && m.Kind == KindPerson }) {
		return Principal{}, ErrNotPerson
	}
	return p, nil
}

// FakeMemberSource is a MemberSource with a fixed answer.
type FakeMemberSource struct {
	mu    sync.Mutex
	list  []Member
	err   error
	calls int
}

// Set makes the source answer list and err.
func (f *FakeMemberSource) Set(err error, list ...Member) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list, f.err = list, err
}

// Calls answers how many times the list was read.
func (f *FakeMemberSource) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// Members implements MemberSource.
func (f *FakeMemberSource) Members(context.Context) ([]Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return slices.Clone(f.list), f.err
}

// FakeSlackPeople is a SlackPeople with one workspace.
type FakeSlackPeople struct {
	mu sync.Mutex
	// Bot is the token that Slack accepts, and People every user.
	Bot    string
	People []SlackUser
	// In holds the members of each channel; nil: every user is in every
	// channel.
	In map[string][]string
	// Err, when set, is answered by every call, and UserErr by User alone.
	Err, UserErr   error
	calls, lookups int
}

// Calls answers how many times the members of a channel were read.
func (f *FakeSlackPeople) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// Members implements SlackPeople.
func (f *FakeSlackPeople) Members(_ context.Context, bot, channel string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.Err != nil {
		return nil, f.Err
	}
	if bot != f.Bot {
		return nil, ErrTokenInvalid
	}
	if f.In != nil {
		ids, ok := f.In[channel]
		if !ok {
			return nil, ErrNotFound
		}
		return slices.Clone(ids), nil
	}
	var out []string
	for _, u := range f.People {
		out = append(out, u.ID)
	}
	return out, nil
}

// Set changes the fields while the desk may be reading names in the
// background.
func (f *FakeSlackPeople) Set(change func(*FakeSlackPeople)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// Lookups answers how many times one user was read.
func (f *FakeSlackPeople) Lookups() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookups
}

// User implements SlackPeople.
func (f *FakeSlackPeople) User(_ context.Context, bot, _, id string) (SlackUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if err := cmp.Or(f.Err, f.UserErr); err != nil {
		return SlackUser{}, err
	}
	if bot != f.Bot {
		return SlackUser{}, ErrTokenInvalid
	}
	for _, u := range f.People {
		if u.ID == id {
			return u, nil
		}
	}
	return SlackUser{}, ErrNotFound
}

// Said is one private text that FakeWhisperer was given. Reply leaves
// Thread and User empty, and puts the address in Channel.
type Said struct{ Channel, Thread, User, Text string }

// FakeWhisperer is a Whisperer and a Replier that keeps what it was given.
type FakeWhisperer struct {
	mu   sync.Mutex
	said []Said
	// Err, when set, is answered by every call.
	Err error
}

// Said answers the texts, in order.
func (f *FakeWhisperer) Said() []Said {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.said)
}

// Whisper implements Whisperer.
func (f *FakeWhisperer) Whisper(_ context.Context, channel, thread, user, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.said = append(f.said, Said{channel, thread, user, text})
	return f.Err
}

// Reply implements Replier.
func (f *FakeWhisperer) Reply(_ context.Context, address, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.said = append(f.said, Said{Channel: address, Text: text})
	return f.Err
}

// FakeAskForms is an AskForms that keeps the forms it opened. Its payload
// is the JSON of an Ask.
type FakeAskForms struct {
	mu       sync.Mutex
	opened   []AskForm
	refusing []Decision
	// Bot is the token it takes ("" takes any), and Err, when set, is
	// answered by OpenAsk.
	Bot string
	Err error
}

// Opened answers the forms, in order.
func (f *FakeAskForms) Opened() []AskForm {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.opened)
}

// OpenAsk implements AskForms.
func (f *FakeAskForms) OpenAsk(_ context.Context, bot, trigger string, form AskForm) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.Err != nil:
		return f.Err
	case f.Bot != "" && bot != f.Bot:
		return ErrTokenInvalid
	case trigger == "":
		return fmt.Errorf("%w: no trigger", ErrBadInput)
	}
	f.opened = append(f.opened, form)
	return nil
}

// ReadAsk implements AskForms.
func (f *FakeAskForms) ReadAsk(payload []byte) (Ask, bool) {
	var a Ask
	err := json.Unmarshal(payload, &a)
	return a, err == nil
}

// ReadDecision implements AskForms: the payload is the JSON of a Decision.
func (f *FakeAskForms) ReadDecision(payload []byte) (Decision, bool) {
	var d Decision
	err := json.Unmarshal(payload, &d)
	if d.Trigger = "trig"; d.Decided != DecisionRefused {
		d.Trigger = ""
	}
	return d, err == nil && d.Decided != ""
}

// OpenRefuse implements AskForms.
func (f *FakeAskForms) OpenRefuse(ctx context.Context, bot string, d Decision) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.Err != nil:
		return f.Err
	case f.Bot != "" && bot != f.Bot:
		return ErrTokenInvalid
	case d.Trigger == "":
		return fmt.Errorf("%w: no trigger", ErrBadInput)
	}
	if end, limited := ctx.Deadline(); !limited || time.Until(end) > 3*time.Second {
		return fmt.Errorf("%w: Slack waits for 3 seconds, and this call can take longer", ErrBadInput)
	}
	f.refusing = append(f.refusing, d)
	return nil
}

// Refusing answers the clicks on Refuse that opened a form, in order.
func (f *FakeAskForms) Refusing() []Decision {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.refusing)
}

// ReadRefusal implements AskForms: the payload is {"refusal": <a Decision>}.
func (f *FakeAskForms) ReadRefusal(payload []byte) (Decision, bool) {
	var p struct {
		Refusal *Decision `json:"refusal"`
	}
	if json.Unmarshal(payload, &p) != nil || p.Refusal == nil {
		return Decision{}, false
	}
	p.Refusal.Decided = DecisionRefused
	return *p.Refusal, true
}

var _ AskForms = (*FakeAskForms)(nil)

// Noted is one note that FakeNoter was given.
type Noted struct{ Bot, Channel, Text string }

// FakeNoter is a Noter that keeps the notes it was given. Err, when set, is
// answered by Note, and nothing is kept.
type FakeNoter struct {
	mu    sync.Mutex
	notes []Noted
	Err   error
}

// Notes answers the notes, in order.
func (f *FakeNoter) Notes() []Noted {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.notes)
}

// Note implements Noter.
func (f *FakeNoter) Note(_ context.Context, bot, channel, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	f.notes = append(f.notes, Noted{Bot: bot, Channel: channel, Text: text})
	return nil
}

var _ Noter = (*FakeNoter)(nil)
