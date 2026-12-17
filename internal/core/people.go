package core

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// This file is the vocabulary and the ports of "talk to agents from Slack"
// (docs/SPEC-0005-agents-in-slack.md): the Slack users that are connected
// to statefs members, and the Talk setting of each link.

// Person is a Slack user of an organization's workspace who is connected
// to a statefs member of that organization.
type Person struct {
	Tenant, Team, SlackUser, Member string
	// ConnectedAt starts the connection: a message that is older is never
	// addressed.
	ConnectedAt time.Time
}

// The permissions of a link. Each has its own setting; none gives another.
const (
	PermTalk    = "talk"    // address an agent (SPEC-0005 §3.1)
	PermApprove = "approve" // answer an agent's question with a button (SPEC-0006)
	// PermInstruct tells an agent to do ordinary work (SPEC-0007 §1). It
	// includes Talk and Approve.
	PermInstruct = "instruct"
	// PermMerge, PermRelease and PermDelete are the sub-permissions of
	// Instruct (SPEC-0007 §1): the person who has one may approve a question
	// that needs it (content.needs). Without Instruct they count as off.
	PermMerge   = "merge"   // approve a merge to a main branch
	PermRelease = "release" // approve a tag, a release or a deploy
	PermDelete  = "delete"  // approve a delete of data, a namespace or a resource
)

// SubPerms are the sub-permissions of Instruct, in the order that pages show.
var SubPerms = []string{PermMerge, PermRelease, PermDelete}

// Parent answers the permission that a sub-permission needs, or "".
func Parent(perm string) string {
	if slices.Contains(SubPerms, perm) {
		return PermInstruct
	}
	return ""
}

// The right that a post carries (content.slack.right, SPEC-0007 §2): the
// widest one that its writer had.
const (
	RightTalk     = "talk"
	RightInstruct = "instruct"
)

// The modes of the setting of a permission (SPEC-0005 §3.1).
const (
	TalkNobody   = "nobody"
	TalkAll      = "all"
	TalkSelected = "selected"
)

// IsPermission tells if a link has a permission of this name.
func IsPermission(name string) bool {
	return name == PermTalk || name == PermApprove || name == PermInstruct || Parent(name) != ""
}

// Includes lists the permissions that a permission gives too (SPEC-0007 §1).
// Instruct gives Talk and Approve. The others give nothing more.
func Includes(perm string) []string {
	if perm == PermInstruct {
		return []string{PermTalk, PermApprove}
	}
	return nil
}

// Grants tells if the permission perm gives the permission want: it is
// the same one, or it includes it. It is the one place of that rule.
func Grants(perm, want string) bool {
	return perm == want || slices.Contains(Includes(perm), want)
}

// Rights is what the settings of a link give to one connected person. It
// is the one place that knows how permissions include each other.
type Rights struct {
	// since holds, for each permission whose setting names the person, when
	// that setting started for them.
	since map[string]time.Time
}

// RightsOf reads the settings of a link, and answers what they give to p. A
// link that does not exist gives nothing.
func RightsOf(ctx context.Context, people People, tenant, conversation string, p Person) (Rights, error) {
	r := Rights{since: map[string]time.Time{}}
	for _, perm := range slices.Concat([]string{PermTalk, PermApprove, PermInstruct}, SubPerms) {
		setting, err := people.Permission(ctx, tenant, conversation, perm)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Rights{}, err
		}
		if since, ok := setting.Allows(p); ok {
			r.since[perm] = since
		}
	}
	return r, nil
}

// Gives tells if a setting gives perm to the person, now or in the past:
// its own, or Instruct, which includes Talk and Approve.
func (r Rights) Gives(perm string) bool {
	if parent := Parent(perm); parent != "" {
		_, own := r.since[perm]
		return own && r.Gives(parent) // a sub-permission is off without its parent
	}
	for have := range r.since {
		if Grants(have, perm) {
			return true
		}
	}
	return false
}

// Right tells what the person had for something that they did at the time
// at. ok is false when no setting that gives perm was older than at: the
// one that counts is the one that gives it. right is RightInstruct when
// Instruct was older than at, and RightTalk when only the other one was.
//
// A sub-permission (Merge, Release, Delete) counts only when its own setting
// and Instruct were both older than at, for this person. This is the one
// place of that rule.
func (r Rights) Right(perm string, at time.Time) (right string, ok bool) {
	instruct, hasInstruct := r.since[PermInstruct]
	instructOK := hasInstruct && at.After(instruct)
	if Parent(perm) != "" {
		own, has := r.since[perm]
		if !has || !at.After(own) || !instructOK {
			return "", false
		}
		return RightInstruct, true
	}
	if instructOK {
		return RightInstruct, true
	}
	since, has := r.since[perm]
	if perm == PermInstruct || !has || !at.After(since) {
		return "", false
	}
	return RightTalk, true
}

// TalkSettings is the setting of one permission of a link, Talk or Approve:
// who has it. The zero value is nobody.
type TalkSettings struct {
	Mode string
	// Since is when Mode was last changed.
	Since time.Time
	// People are the selected people, ordered by Slack user id; empty
	// unless Mode is TalkSelected.
	People []TalkPerson
	// ChangedBy and ChangedAt name the admin who made the last change.
	ChangedBy string
	ChangedAt time.Time
}

// TalkPerson is one selected Slack user.
type TalkPerson struct {
	SlackUser string
	// Member is the statefs member that the selection is for: the one the
	// Slack user was connected to when an admin selected them, or the first
	// one they connected to after that. "" is a Slack user who has not
	// connected yet. When the Slack user connects to another member, the
	// selection does not follow: an admin must select them again.
	Member string
	// Since is when the admin selected them.
	Since time.Time
}

// Allows tells if the setting gives a connected person the permission, and
// since when.
func (s TalkSettings) Allows(p Person) (since time.Time, ok bool) {
	switch s.Mode {
	case TalkAll:
		return s.Since, true
	case TalkSelected:
		for _, t := range s.People {
			if t.SlackUser == p.SlackUser && t.Member == p.Member && p.Member != "" {
				return t.Since, true
			}
		}
	}
	return time.Time{}, false
}

// MergeTalk answers the setting to store when an admin sets next over old.
// connected holds the member of each connected Slack user. It is the rule
// of People.SetPermissions, for every store. A selected person that is the same as
// before stays as it is, also when its selection has stopped: a save for
// another reason never selects somebody again. Any other selected person
// must name the member that the Slack user is connected to now ("" for
// none), or the answer is ErrSelectionChanged. What did not change keeps its
// Since, so that only a new permission starts now.
func MergeTalk(old, next TalkSettings, connected map[string]string) (TalkSettings, error) {
	out := TalkSettings{Mode: next.Mode, Since: next.ChangedAt, ChangedBy: next.ChangedBy, ChangedAt: next.ChangedAt}
	if old.Mode == next.Mode && !old.Since.IsZero() {
		out.Since = old.Since
	}
	before := map[string]TalkPerson{}
	for _, p := range old.People {
		before[p.SlackUser] = p
	}
	for _, p := range next.People {
		if was, ok := before[p.SlackUser]; ok && was.Member == p.Member {
			out.People = append(out.People, was)
			continue
		}
		if p.Member != connected[p.SlackUser] {
			return TalkSettings{}, ErrSelectionChanged
		}
		p.Since = next.ChangedAt
		out.People = append(out.People, p)
	}
	slices.SortFunc(out.People, func(x, y TalkPerson) int { return strings.Compare(x.SlackUser, y.SlackUser) })
	return out, nil
}

// ConnectCode is a connection that waits for the person to confirm it in
// home. Only the hash of the code is stored.
type ConnectCode struct {
	// CodeHash is StateHash of the code.
	CodeHash string
	// Tenant, Team and SlackUser are what the code is for. Slack said them,
	// in the signed command; nothing of the browser can change them.
	Tenant, Team, SlackUser string
	// SealedReply is Slack's response address of the command, sealed
	// (FieldReplyURL), or empty. It tells the Slack side about the
	// connection.
	SealedReply []byte
	ExpiresAt   time.Time
}

// Errors of the connected people.
var (
	// ErrPersonTaken: the statefs member is connected to another Slack user
	// of the workspace.
	ErrPersonTaken = errors.New("the statefs member is connected to another Slack user")
	// ErrNotPerson: the token is valid, and it is not a person of the
	// organization who can read its members.
	ErrNotPerson = errors.New("not a person of the organization with read")
	// ErrWrongOrg: the account is of another organization than the one that
	// owns the Slack workspace.
	ErrWrongOrg = errors.New("the Slack workspace belongs to another organization")
	// ErrCodeExpired: the code of a connection is unknown, was used or has
	// expired.
	ErrCodeExpired = errors.New("the connect link is unknown, used or expired")
	// ErrSelectionChanged: a selected Slack user is connected to another
	// member than the one the admin's page showed.
	ErrSelectionChanged = errors.New("the connection of a selected Slack user changed")
)

// People is the store of the connected people, of the Talk settings and of
// the waiting connections.
type People interface {
	// PutPerson connects a Slack user to a member, and replaces the
	// connection that the Slack user has. In the same step, every selection
	// of the Slack user that waits for a member gets this one. It answers
	// ErrPersonTaken when the member is connected to another Slack user of
	// the same workspace, and ErrNotFound when the organization has no
	// record.
	PutPerson(ctx context.Context, p Person) error
	// Person answers the connection of a Slack user, or ErrNotFound.
	Person(ctx context.Context, tenant, team, slackUser string) (Person, error)
	// PeopleOf answers the connections of an organization's workspace,
	// ordered by Slack user id.
	PeopleOf(ctx context.Context, tenant, team string) ([]Person, error)
	// DeletePerson ends the connection of a Slack user, when it is still the
	// connection to member ("" for any member). It answers nil when there is
	// none.
	DeletePerson(ctx context.Context, tenant, team, slackUser, member string) error

	// Permission answers the setting of one permission (PermTalk,
	// PermApprove) of a link. A link that no admin set has the mode nobody.
	// It answers ErrNotFound for an unknown link, and ErrBadInput for an
	// unknown permission.
	Permission(ctx context.Context, tenant, conversation, perm string) (TalkSettings, error)
	// SetPermissions replaces the settings in next, by permission, in one
	// step, and leaves the others. The rule is MergeTalk: ErrSelectionChanged,
	// and then nothing changes, when a newly selected person is connected to
	// another member than next says. It answers ErrNotFound for an unknown
	// link.
	//
	// A setting belongs to the pair of a conversation and a channel:
	// Orgs.DeleteLink, and an Orgs.PutLink with another conversation id or
	// another channel, end it.
	SetPermissions(ctx context.Context, tenant, team, conversation string, next map[string]TalkSettings) error

	// PutAgents replaces the agents that can be picked in a link. It does
	// nothing for an unknown link. The list belongs to the link, not to a
	// permission: it goes when the link goes, and when the link gets another
	// channel or conversation id (Orgs.DeleteLink, Orgs.PutLink). Whether a
	// link needs a list is for the caller (Addresser.ShareAgents).
	PutAgents(ctx context.Context, tenant, conversation string, agents []Agent) error
	// AgentsOf answers the agents of a link, the last active first. It
	// answers none for an unknown link.
	AgentsOf(ctx context.Context, tenant, conversation string) ([]Agent, error)

	// SaveCode stores a waiting connection. It replaces the one that the
	// same Slack user has.
	SaveCode(ctx context.Context, c ConnectCode) error
	// Code answers a waiting connection and leaves it, or ErrNotFound. The
	// caller checks ExpiresAt.
	Code(ctx context.Context, codeHash string) (ConnectCode, error)
	// TakeCode is Code, and deletes it in the same step, so that a code
	// works once.
	TakeCode(ctx context.Context, codeHash string) (ConnectCode, error)
	// PruneCodes deletes the waiting connections that expired before now.
	PruneCodes(ctx context.Context, now time.Time) (int, error)
}

// MemberCheck tells which person an acting token is, without an admin
// check (SPEC-0005 §7).
type MemberCheck interface {
	// Person answers the person of an acting token. It asks the directory
	// with that token, and answers the claims only when the directory
	// accepted it and lists the token's sub as a live member of kind person.
	// ErrUnauthorized: the directory does not accept the token. ErrNotPerson:
	// the seat may not read the members, or is not a person of the list.
	Person(ctx context.Context, bearer string) (Principal, error)
}

// MemberSource lists the live members of one organization with the
// gateway's own seat.
type MemberSource interface {
	Members(ctx context.Context) ([]Member, error)
}

// SlackUser is a person of a Slack workspace, as a page shows them.
type SlackUser struct {
	ID, Name, RealName, Picture string
	// Outside marks a user that can never be connected: a bot, a deleted
	// user, or a user of another workspace.
	Outside bool
}

// SlackPeople reads the people of a workspace.
type SlackPeople interface {
	// Members answers the ids of everyone in a channel, bots too. It answers
	// ErrNotFound when the bot cannot see the channel, and ErrTokenInvalid
	// when Slack refuses the token.
	Members(ctx context.Context, botToken, channel string) ([]string, error)
	// User answers one user, or ErrNotFound. Outside is set for a user who is
	// not a person of the workspace team. It never asks for email addresses.
	User(ctx context.Context, botToken, team, id string) (SlackUser, error)
}

// Whisperer answers one person in a channel: only they see the text.
type Whisperer interface {
	// Whisper sends text (mrkdwn) to user in the channel, in the thread when
	// thread is not "".
	Whisper(ctx context.Context, channel, thread, user, text string) error
}

// Noter posts a short note to a Slack channel, as the bot, for everyone in it
// to see. The text is mrkdwn that the caller escaped; the adapter turns no
// name into a mention.
type Noter interface {
	// Note posts text to channel with the bot token.
	Note(ctx context.Context, botToken, channel, text string) error
}

// Replier answers a command after its request ended, at the response
// address that Slack gave.
type Replier interface {
	// Reply sends text to the person who typed the command. It refuses an
	// address that is not Slack's.
	Reply(ctx context.Context, address, text string) error
}

// FieldReplyURL is the sealed response address of a waiting connection.
const FieldReplyURL = "reply_url"
