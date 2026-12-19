package core

import (
	"context"
	"time"
)

// Post is one row of a conversation, in the fields this bridge reads or
// writes (SPEC §4.5, §4.6). The statefs adapter maps it to parley's row
// shape and back.
type Post struct {
	EventID, Kind, Role, Source, Identity, By, Participant string
	Session                                                string // session_id: the client session that wrote it
	To, Thread, ReplyTo                                    string
	CC, Tags                                               []string
	TSMs                                                   int64
	Text                                                   string         // content.text
	Content                                                map[string]any // the rest of content, as read
	Position                                               int64          // where it was read; -1 when not yet stored
}

// HasTag tells if the post carries the tag.
func (p Post) HasTag(tag string) bool {
	for _, t := range p.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// Message is one Slack message, in the fields the bridge reads.
type Message struct {
	Team, Channel, TS, ThreadTS, User, BotID, Subtype, Text, Permalink string
	// DeletedTS is, for a message_deleted event, the ts of the message that
	// was deleted. TS is then the ts of the delete event.
	DeletedTS string
	Files     []string
	// ReplyCount and LatestReply are, for a thread root read from
	// History, how many replies it has and the ts of the newest. Catch-up
	// reads the replies of a thread only when LatestReply is newer than
	// what it read before (SPEC §4.3).
	ReplyCount  int
	LatestReply string
}

// OutMessage is a Slack message to send. When Markdown is empty the
// message is plain text: Fallback only.
type OutMessage struct {
	Channel, ThreadTS, Username, IconEmoji, Context, Markdown, Fallback string
	// Action (mrkdwn) says what the agent asks to do (SPEC-0010).
	Action string
	// Buttons, when not empty, is the event id of the question that the
	// message shows: it gets the buttons Approve and Refuse. NoApprove leaves
	// Approve out: nobody can approve the question.
	Buttons   string
	NoApprove bool
	// Shown is the mark of Action that the button Approve carries.
	Shown string
	// Revoke, when not empty, is the event id of the question whose approval
	// the button Revoke takes back.
	Revoke string
	// Decision (mrkdwn) says who answered the question.
	Decision string
}

// Channel is what conversations.info says about a Slack channel.
type Channel struct {
	ID, Name                                       string
	Private, Archived, IM, MPIM, ExtShared, Member bool
	// PendingExtShared: the channel waits to be shared with another
	// workspace. Slack says to treat it as shared.
	PendingExtShared bool
}

// Link is one conversation and one Slack channel (SPEC §4.1).
//
// Kinds, when not empty, replaces the configured out kinds for this link:
// a link opts in to work kinds here (SPEC §4.2 step 4).
type Link struct {
	Conversation, ConversationID, Channel string
	Kinds                                 []string
}

// Key names the link in the journal: the conversation and the channel.
func (l Link) Key() string { return l.Conversation + "\x00" + l.Channel }

// The directions of a pair.
const (
	DirOut = "out" // a post that went to Slack
	DirIn  = "in"  // a Slack message that became a post
	// DirDrop marks a Slack message that the per-user limit dropped. It
	// has no post and no event id; its pair only makes the drop final, so
	// catch-up does not read the message again (SPEC §4.3).
	DirDrop = "drop"
)

// Pair says that one post and one Slack message are the same thing.
type Pair struct {
	EventID      string
	Conversation string // the name of the link
	// ConversationID is the stored conversation. A decision belongs to the
	// stored question (conversation id and event id), not to a link name.
	ConversationID string
	Channel        string
	TS             string // the Slack message
	ThreadTS       string // the Slack thread root, when the message is a reply
	Thread         string // the post's thread root (an event id)
	Dir            string // DirOut, DirIn or DirDrop
	// Session is the full session id of the agent that a reply in the
	// message's Slack thread is addressed to (SPEC-0005 §4): for a pair of
	// DirOut the one that wrote the post, for a pair of DirIn the one that
	// the message was addressed to. "" is nobody.
	Session string
	// Position is, for a pair of DirOut, where the post is stored. NoPosition
	// says that the journal has none (a pair of an old version): such a
	// question cannot be answered.
	Position int64
}

// NoPosition is the position of a pair that the journal holds with no
// position. 0 is a true position, so "none" is another number.
const NoPosition int64 = -1

// PairLookup is the part of State that Render and Translate use.
type PairLookup interface {
	// Root answers the Slack thread that a reply to this post belongs in:
	// the thread root of the message paired with the post, or that message
	// itself when it is top level.
	Root(eventID string) (channel, ts string, ok bool)
	// Post answers the pair of a Slack message.
	Post(channel, ts string) (Pair, bool)
}

// The types of journal rows (SPEC §4.4).
const (
	EntryPair = "pair"
	// EntryDecision: somebody answered the question EventID with a button.
	EntryDecision = "decision"
	EntryOut      = "out"
	EntryIn       = "in"
	// EntryFloor: nothing at or before TS is carried in. It is written when
	// a link runs again after a private or shared refusal, so what was
	// written while the channel was not public stays out (SPEC §4.1).
	EntryFloor = "floor"
	// EntryHidden: the link was refused because its channel is private or
	// shared; TS is how far the channel was seen public. A later floor row
	// of the link ends it (SPEC §4.1).
	EntryHidden = "hidden"
)

// JournalEntry is one journal row. Type says which fields are used: pair
// uses EventID, Channel, TS, ThreadTS, Thread, Dir, Session; out uses Position; in,
// floor and hidden use TS; decision uses EventID, TS, Dir (the decision) and
// Position (when the window of an approval ends, in Unix ms; 0 is none). Conversation and Channel are set on every row.
type JournalEntry struct {
	Type         string
	Conversation string
	// ConversationID is the id of the stored conversation. A decision (and a
	// pair) holds it: the name of a link can get another conversation later.
	// An entry of v0.4.1 has none.
	ConversationID string
	Channel        string
	EventID        string
	TS             string
	ThreadTS       string
	Thread         string
	Dir            string
	Session        string
	Position       int64
}

// Clock is the time the use cases see. A test replaces it.
type Clock interface {
	Now() time.Time
	// Sleep waits d, or until ctx ends, and returns ctx.Err() in that case.
	Sleep(ctx context.Context, d time.Duration) error
}
