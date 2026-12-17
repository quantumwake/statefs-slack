package core

import (
	"errors"
	"fmt"
	"time"
)

// Errors of the ports. Adapters wrap them with detail; callers test with
// errors.Is.
var (
	// ErrNotFound: a conversation, a channel or a user does not exist, or
	// the identity cannot see it.
	ErrNotFound = errors.New("not found")
	// ErrNoAccess: the identity cannot read and write the conversation.
	ErrNoAccess = errors.New("no read and write access")
	// ErrConversationMismatch: the conversation of a link's id has another
	// display name than the link's (home sends both).
	ErrConversationMismatch = errors.New("the conversation of the id has another name")
	// ErrRateLimited: Slack asked the caller to wait (HTTP 429), or a limit
	// of the gateway did (Limiter). See RateLimitError for the wait.
	ErrRateLimited = errors.New("rate limited")
	// ErrRejected: Slack refused this message for good, for example
	// msg_too_long or invalid_blocks. Sending it again does not help.
	ErrRejected = errors.New("message rejected")
	// ErrBadPost: a post the bridge must never write (S4). See CheckBridgePost.
	ErrBadPost = errors.New("a post the bridge must not write")
	// ErrKindNotAllowed: the conversation has kind rules, and they do not let
	// the bridge write a post of this kind. Nothing was stored, and a new try
	// gets the same answer until an admin changes the rules.
	ErrKindNotAllowed = errors.New("the conversation does not allow this kind of post")
)

// The reasons Links refuses a link (SPEC §4.1).
var (
	// ErrPrivateChannel: the channel is private, and the workspace approved
	// the Slack app before it could read private channels.
	ErrPrivateChannel = errors.New("the channel is private, and the Slack app may not read private channels yet")
	ErrArchived       = errors.New("the channel is archived")
	ErrDirectMessage  = errors.New("the channel is a direct or group message")
	ErrSharedChannel  = errors.New("the channel is shared with another workspace")
	ErrNotMember      = errors.New("the bot is not a member of the channel")
)

// RateLimitError is the error of a 429. It is ErrRateLimited.
type RateLimitError struct{ After time.Duration }

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("rate limited: retry after %s", e.After)
}

// Is makes errors.Is(err, ErrRateLimited) true.
func (e *RateLimitError) Is(target error) bool { return target == ErrRateLimited }

// RetryAfter answers the wait that a rate limit error asks for, or def
// when err does not carry one.
func RetryAfter(err error, def time.Duration) time.Duration {
	var rl *RateLimitError
	if errors.As(err, &rl) && rl.After > 0 {
		return rl.After
	}
	return def
}

// Errors of the settings of a link's people.
var (
	// ErrNotInChannel: a selected person is not in the Slack channel of the
	// link.
	ErrNotInChannel = errors.New("not in the Slack channel of the link")
	// ErrNamesLoading: a search found nobody, and the names of a large
	// channel are still being read.
	ErrNamesLoading = errors.New("the names of the channel are still being read")
)
