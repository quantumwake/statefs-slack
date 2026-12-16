package core

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// How an address was made (content.slack.address).
const (
	AddressThread = "thread" // a reply in the thread of an agent: one that the agent started, or that a person started with a message to it
	AddressName   = "name"   // the message starts with the agent's name
	AddressButton = "button" // the person answered the agent's question with a button
	AddressPicker = "picker" // the person picked the agent in the form of /statefs ask
)

// Address is who a Slack message is addressed to. The zero value addresses
// nobody.
type Address struct {
	// To is the full session id of one agent; "" is nobody.
	To string
	// ReplyTo is the post that a thread reply answers.
	ReplyTo string
	// Member is the statefs member who wrote the message, and How is
	// AddressThread, AddressName or AddressPicker.
	Member, How string
	// Handle is the name of the agent, when the agent was found in the list.
	Handle string
	// Right is the widest right that the writer had when the address was
	// made: RightTalk or RightInstruct. It goes on the post
	// (content.slack.right, SPEC-0007 §2).
	Right string
	// Note is a private answer to the writer, when there is something to
	// say (mrkdwn).
	Note string
}

// put adds the address to a post: an instruction is a post.instruct, and any
// other addressed message stays a post.comment. An address of nobody leaves
// the post as Translate made it.
func (a Address) put(p Post) Post {
	if a.To == "" {
		return p
	}
	// What was in the post before stays, but the decided values win: a post
	// that came with a "right", a "member" or an "address" cannot keep it.
	info := map[string]any{}
	old, _ := p.Content["slack"].(map[string]any)
	for k, v := range old {
		info[k] = v
	}
	delete(info, "right")
	info["member"], info["address"] = a.Member, a.How
	if a.Right != "" {
		info["right"] = a.Right
	}
	p.Content = map[string]any{"slack": info}
	p.To, p.ReplyTo = a.To, a.ReplyTo
	if a.Right == RightInstruct {
		p.Kind = kindInstruct
	}
	return p
}

// AddresserConfig configures Addresser.
type AddresserConfig struct {
	// Tenant, Org and Team name the organization, its name for people, and
	// its Slack workspace.
	Tenant, Org, Team string
	// Since is when the organization was last connected, reconnected or
	// resumed after a pause: an older message is never addressed, because
	// nobody is while the organization is paused or disconnected.
	Since time.Time
	// PerTenMinutes is the most addressed messages of one member in 10
	// minutes (default 20).
	PerTenMinutes int
}

// Addresser decides who a Slack message is addressed to (SPEC-0005 §3, §4).
// A nil Addresser addresses nobody.
type Addresser struct {
	cfg     AddresserConfig
	people  People
	members *MemberList
	agents  *Agents
	spent   *Limiter
}

// NewAddresser builds an Addresser.
func NewAddresser(cfg AddresserConfig, people People, members *MemberList, agents *Agents, clock Clock) *Addresser {
	if cfg.PerTenMinutes <= 0 {
		cfg.PerTenMinutes = 20
	}
	return &Addresser{cfg: cfg, people: people, members: members, agents: agents, spent: NewLimiter(cfg.PerTenMinutes, 10*time.Minute, clock)}
}

// typedName matches the first word of a message that starts with an
// agent's name: "@coder-two …", or the name after a mention of the bot,
// "@statefs coder-two …". One comma or colon may follow the name. Slack
// writes a mention of the bot as <@UBOT>, or <@UBOT|statefs>.
var typedName = regexp.MustCompile(`^@([A-Za-z0-9._-]{1,64}?)[,:]?(?:\s|$)`)

var (
	botMention  = regexp.MustCompile(`^<@([UW][A-Z0-9]+)(?:\|[^>]*)?>\s+`)
	botByName   = regexp.MustCompile(`^@statefs\s+`)
	broadcastTo = []string{"everyone", "here", "channel"}
)

// TypedName answers the agent's name that a message starts with, as its
// writer typed it, or "". It reads only what the person wrote: the line
// that the bridge adds for a file is not part of text.
func TypedName(text, bot string) string {
	text = strings.TrimSpace(text)
	rest := text
	if m := botMention.FindStringSubmatch(text); m != nil && m[1] == bot {
		rest = text[len(m[0]):]
	} else if m := botByName.FindString(text); m != "" {
		rest = text[len(m):]
	}
	if rest != text && !strings.HasPrefix(rest, "@") {
		rest = "@" + rest
	}
	m := typedName.FindStringSubmatch(rest)
	if m == nil || slices.Contains(broadcastTo, strings.ToLower(m[1])) {
		return ""
	}
	return m[1]
}

// Find answers who a message is addressed to. Nobody is the answer unless
// every part of the rule holds: the writer is connected, their member is in
// the organization now, the link's Talk setting lets them, the message is
// younger than all of that, and it names one agent. An error means that a
// store or the directory's conversations did not answer: the caller tries
// the message again.
func (a *Addresser) Find(ctx context.Context, l Link, m Message, bot string, pairs PairLookup) (Address, error) {
	if a == nil {
		return Address{}, nil
	}
	name := TypedName(m.Text, bot)
	var root Pair
	if name == "" {
		var ok bool
		root, ok = replyRoot(m, pairs)
		if !ok || !IsSessionID(root.Session) {
			return Address{}, nil // the thread is of no agent: a person started it, and addressed nobody
		}
	}

	member, right, why, err := a.allowed(ctx, l, m)
	if err != nil {
		return Address{}, err
	}
	if why != "" {
		if name == "" {
			why = "" // a reply in a thread is an ordinary message: say nothing
		}
		return Address{Note: why}, nil
	}

	found := Address{To: root.Session, ReplyTo: root.EventID, Member: member, How: AddressThread, Right: right}
	if name != "" {
		agents, err := a.agents.List(ctx, l)
		if err != nil {
			return Address{}, err
		}
		to, note := pick(agents, name)
		if to == "" {
			return Address{Note: note}, nil
		}
		found = Address{To: to, Member: member, How: AddressName, Handle: name, Right: right}
	}
	return a.spend(found), nil
}

// Pick is Find for a person who picked the agent in a form: m says who
// asks, where and when, and session is the agent.
func (a *Addresser) Pick(ctx context.Context, l Link, m Message, session string) (Address, error) {
	found, err := a.Recheck(ctx, l, m, session)
	if err != nil || found.To == "" {
		return found, err
	}
	return a.spend(found), nil
}

// Recheck is Pick that does not count the address against the member's
// limit. A question that is tried again calls it before it is posted, so that
// the right of its writer is the one of now, and the limit is spent one time.
func (a *Addresser) Recheck(ctx context.Context, l Link, m Message, session string) (Address, error) {
	if a == nil {
		return Address{Note: "Nobody can talk to agents in this channel."}, nil
	}
	member, right, why, err := a.allowed(ctx, l, m)
	if err != nil || why != "" {
		return Address{Note: why}, err
	}
	agents, err := a.agents.List(ctx, l)
	if err != nil {
		return Address{}, err
	}
	i := slices.IndexFunc(agents, func(ag Agent) bool { return ag.Session == session })
	if i < 0 {
		return Address{Note: "Your question was not sent: the agent that you picked did not post here in the last 24 hours."}, nil
	}
	return Address{To: session, Member: member, How: AddressPicker, Handle: agents[i].Handle, Right: right}, nil
}

// spend counts an address for its member, and answers nobody when they
// sent too many.
func (a *Addresser) spend(found Address) Address {
	if ok, wait := a.spent.Allow(found.Member); !ok {
		return Address{Note: fmt.Sprintf("You sent many messages to agents, so this one did not wake anyone. Try again in %d minutes.", int(wait/time.Minute)+1)}
	}
	return found
}

// refusal is why a person does not have a permission.
type refusal int

const (
	granted refusal = iota
	notConnected
	notAllowed
	cannotCheck
	notMember
	tooOld
)

// allowed answers the member of the writer and their right when they may
// address an agent with this message, or why they may not (a private answer
// for them). The right is read in the same step as the permission.
func (a *Addresser) allowed(ctx context.Context, l Link, m Message) (member, right, why string, err error) {
	member, right, no, err := a.has(ctx, l, PermTalk, m.User, TSTime(m.TS))
	org := EscapeSlack(a.cfg.Org)
	return member, right, map[refusal]string{
		notConnected: "This message did not wake an agent. First connect your statefs account: type `/statefs connect`.",
		notAllowed:   "You cannot talk to agents in this channel. Ask an admin of " + org + ".",
		cannotCheck:  "statefs cannot check your account now, so this message did not wake an agent. Try again in some minutes.",
		notMember:    "Your statefs account is not in " + org + " any more, so this message did not wake an agent.",
		tooOld:       "This message is older than your permission, so it did not wake an agent. Send it again.",
	}[no], err
}

// MayApprove answers the member of a Slack user when they may approve in a
// link with a click at the time at, or why they may not (a private answer
// for them).
func (a *Addresser) MayApprove(ctx context.Context, l Link, user string, at time.Time) (member, why string, err error) {
	return a.MayDecide(ctx, l, user, at, PermApprove)
}

// MayDecide is MayApprove for a click that needs perm: PermApprove for a
// usual question, or Merge, Release or Delete for a question with a needs.
// A sub-permission counts only with Instruct (Rights.Right).
func (a *Addresser) MayDecide(ctx context.Context, l Link, user string, at time.Time, perm string) (member, why string, err error) {
	if a == nil {
		return "", "Nobody can approve in this channel.", nil
	}
	member, _, no, err := a.has(ctx, l, perm, user, at)
	org := EscapeSlack(a.cfg.Org)
	cannot := "You cannot approve in this channel, so your click did not count. Ask an admin of " + org + "."
	if Parent(perm) != "" {
		cannot = "This question needs " + NeedsLabel(perm) + ", and you do not have it in this channel, so your click did not count. Ask an admin of " + org + "."
	}
	return member, map[refusal]string{
		notConnected: "Your click did not count. First connect your statefs account: type `/statefs connect`.",
		notAllowed:   cannot,
		cannotCheck:  "statefs cannot check your account now, so your click did not count. Try again in some minutes.",
		notMember:    "Your statefs account is not in " + org + " any more, so your click did not count.",
		tooOld:       "Your click is older than your permission, so it did not count. Click again.",
	}[no], err
}

// has answers the member of a Slack user and their right when they have a
// permission of a link for something that they did at the time at: they are
// connected, a setting of the link names them (RightsOf: the permission, or
// Instruct, which includes it), their member is in the organization now, and
// all of that was so before at. The setting that counts for the time is the
// one that gives the permission.
func (a *Addresser) has(ctx context.Context, l Link, perm, user string, at time.Time) (member, right string, no refusal, err error) {
	p, err := a.people.Person(ctx, a.cfg.Tenant, a.cfg.Team, user)
	if errors.Is(err, ErrNotFound) {
		return "", "", notConnected, nil
	}
	if err != nil {
		return "", "", 0, fmt.Errorf("look up a connected person: %w", err)
	}
	rights, err := RightsOf(ctx, a.people, a.cfg.Tenant, l.Conversation, p)
	if err != nil {
		return "", "", 0, fmt.Errorf("read the link's settings: %w", err)
	}
	if !rights.Gives(perm) {
		return "", "", notAllowed, nil
	}
	in, known := a.members.Has(ctx, p.Member, p.ConnectedAt)
	if !known {
		return "", "", cannotCheck, nil
	}
	if !in {
		return "", "", notMember, nil
	}
	if !at.After(p.ConnectedAt) || !at.After(a.cfg.Since) {
		return "", "", tooOld, nil
	}
	right, ok := rights.Right(perm, at)
	if !ok {
		return "", "", tooOld, nil
	}
	return p.Member, right, granted, nil
}

// pick answers the session of the one agent with this handle, or what to
// tell the writer when there is none, or more than one.
func pick(agents []Agent, name string) (session, note string) {
	var same []Agent
	var all []string
	for _, ag := range agents {
		if ag.Handle == name {
			same = append(same, ag)
		}
		if h := "`" + ag.Handle + "`"; !slices.Contains(all, h) {
			all = append(all, h)
		}
	}
	switch {
	case len(same) == 1:
		return same[0].Session, ""
	case len(same) > 1:
		ids := make([]string, len(same))
		for i, ag := range same {
			ids[i] = "`#" + shortSession(ag.Session) + "`"
		}
		return "", fmt.Sprintf("%d agents here have the name `%s` (%s), so this message did not wake one. Reply in the thread of the agent's message.", len(same), name, strings.Join(ids, ", "))
	case len(all) == 0:
		return "", "No agent here has the name `" + name + "`. No agent posted here in the last 24 hours."
	}
	const most = 20
	if len(all) > most {
		all = append(all[:most], "…")
	}
	return "", "No agent here has the name `" + name + "`. Agents here: " + strings.Join(all, ", ") + "."
}

// Sweep ends the connections of people who are not in the organization any
// more. It ends none when the directory does not give a good list.
func (a *Addresser) Sweep(ctx context.Context) (int, error) {
	people, err := a.people.PeopleOf(ctx, a.cfg.Tenant, a.cfg.Team)
	if err != nil || len(people) == 0 {
		return 0, err
	}
	gone, err := a.members.Gone(ctx, people)
	if err != nil {
		return 0, err
	}
	for i, p := range gone {
		if err := a.people.DeletePerson(ctx, p.Tenant, p.Team, p.SlackUser, p.Member); err != nil {
			return i, err
		}
	}
	return len(gone), nil
}

// ShareAgents stores the agents of each link that lets somebody address an
// agent (Talk or Instruct), for the form of /statefs ask. A link that lets
// nobody costs one read of each setting. One link that fails does not hold back the others.
func (a *Addresser) ShareAgents(ctx context.Context, links []Link) error {
	var errs []error
	for _, l := range links {
		errs = append(errs, a.share(ctx, l))
	}
	return errors.Join(errs...)
}

func (a *Addresser) share(ctx context.Context, l Link) error {
	// Any setting that lets somebody address an agent (Talk, or Instruct,
	// which includes it) makes the list needed.
	for _, perm := range []string{PermTalk, PermApprove, PermInstruct} {
		if !Grants(perm, PermTalk) {
			continue
		}
		setting, err := a.people.Permission(ctx, a.cfg.Tenant, l.Conversation, perm)
		if errors.Is(err, ErrNotFound) {
			return nil // no such link
		}
		if err != nil {
			return fmt.Errorf("read the link's settings: %w", err)
		}
		if setting.Mode != TalkNobody && setting.Mode != "" {
			return a.shareList(ctx, l)
		}
	}
	return nil
}

func (a *Addresser) shareList(ctx context.Context, l Link) error {
	agents, err := a.agents.List(ctx, l)
	if err != nil {
		return err
	}
	slices.SortStableFunc(agents, func(x, y Agent) int { return y.LastActive.Compare(x.LastActive) })
	return a.people.PutAgents(ctx, a.cfg.Tenant, l.Conversation, agents[:min(len(agents), MaxAskAgents)])
}
