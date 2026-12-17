package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Links checks a link before it runs, and again while it runs (SPEC
// §4.1).
type Links struct {
	conv  Conversations
	slack Slack
	join  bool

	mu    sync.Mutex
	tried map[string]bool // channel → a join was tried
}

// Joiner is a Slack that can make the bot join a public channel
// (conversations.join). It is not a port of its own: the Slack adapter's
// Client has the method, and Links uses it when it can.
type Joiner interface {
	Join(ctx context.Context, channel string) error
}

// WithJoin makes Check join a public channel that the bot is not in, once
// for each channel in the life of this Links, so that nobody needs /invite
// (SPEC-0003 §5). A join that fails leaves the link refused as
// not_member, as without it. The gateway turns it on for the
// organizations that Add to Slack installed: their app has the scope
// channels:join.
func (k *Links) WithJoin() *Links {
	k.join, k.tried = true, map[string]bool{}
	return k
}

// NewLinks builds the checker.
func NewLinks(c Conversations, s Slack) *Links { return &Links{conv: c, slack: s} }

// Check answers the link with its conversation id, or why the link is
// refused. A link that names its conversation's id (home sends it) is
// checked by that id and its name (Conversations.ResolveID); a link with
// a name alone is resolved by the name. The reasons are errors that errors.Is knows: ErrNotFound and
// ErrNoAccess for the conversation, ErrNotFound for a channel Slack does
// not show, and ErrDirectMessage, ErrPrivateChannel, ErrSharedChannel,
// ErrArchived and ErrNotMember for the channel.
//
// A channel, public or private, can be linked when it is not a direct or
// group message, not shared with another workspace and not archived, and the
// bot is in it. Only a person of a private channel can invite the bot, so
// the bot in it is that channel's consent. ErrPrivateChannel comes from the
// Slack adapter: the app has no scope for private channels.
func (k *Links) Check(ctx context.Context, l Link) (Link, error) {
	var id string
	var err error
	if l.ConversationID != "" {
		id, err = k.conv.ResolveID(ctx, l.Conversation, l.ConversationID)
	} else {
		id, err = k.conv.Resolve(ctx, l.Conversation)
	}
	if err != nil {
		return l, fmt.Errorf("conversation %q: %w", l.Conversation, err)
	}
	l.ConversationID = id

	ch, err := k.slack.Channel(ctx, l.Channel)
	if err != nil {
		return l, fmt.Errorf("channel %s: %w", l.Channel, err)
	}
	err = LinkableChannel(ch)
	if errors.Is(err, ErrNotMember) && !ch.Private && k.joinOnce(ctx, l.Channel) {
		if ch, cerr := k.slack.Channel(ctx, l.Channel); cerr == nil {
			err = LinkableChannel(ch)
		}
	}
	if err != nil {
		return l, fmt.Errorf("channel %s: %w", l.Channel, err)
	}
	return l, nil
}

// joinOnce joins a public channel that the bot is not in, the first time
// it is asked for that channel, and tells if the bot joined.
func (k *Links) joinOnce(ctx context.Context, channel string) bool {
	j, ok := k.slack.(Joiner)
	if !k.join || !ok {
		return false
	}
	k.mu.Lock()
	again := k.tried[channel]
	k.tried[channel] = true
	k.mu.Unlock()
	return !again && j.Join(ctx, channel) == nil
}

// LinkableChannel answers why a channel may not be linked, or nil.
func LinkableChannel(ch Channel) error {
	switch {
	case ch.IM || ch.MPIM:
		return ErrDirectMessage
	case ch.ExtShared || ch.PendingExtShared:
		return ErrSharedChannel
	case ch.Archived:
		return ErrArchived
	case !ch.Member:
		return ErrNotMember
	}
	return nil
}

// Reason is a short word for a refusal, for logs and metrics.
func Reason(err error) string {
	switch {
	case errors.Is(err, ErrDirectMessage):
		return "direct_message"
	case errors.Is(err, ErrPrivateChannel):
		return "private"
	case errors.Is(err, ErrSharedChannel):
		return "shared"
	case errors.Is(err, ErrArchived):
		return "archived"
	case errors.Is(err, ErrNotMember):
		return "not_member"
	case errors.Is(err, ErrConversationMismatch):
		return "conversation_mismatch"
	case errors.Is(err, ErrNoAccess):
		return "no_access"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	}
	return "error"
}
