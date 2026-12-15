package core

import (
	"context"
	"time"
)

// Conversations is a statefs tenant's conversations, as the bridge sees
// them: namespaces that hold parley posts (SPEC §4.6).
type Conversations interface {
	// Resolve finds a conversation by its display name and answers its
	// id. It answers ErrNotFound when the tenant has no such conversation,
	// and ErrNoAccess when the identity cannot both read and write it.
	Resolve(ctx context.Context, name string) (id string, err error)
	// ResolveID checks a conversation that the caller names by its id and
	// its display name both, and answers the id: two conversations can
	// have one name. It answers ErrConversationMismatch when the
	// conversation of id has another display name, ErrNotFound when the
	// tenant has no conversation with this id, and ErrNoAccess when the
	// identity cannot both read and write it.
	ResolveID(ctx context.Context, name, id string) (string, error)
	// Head answers the position that the next appended post gets: the
	// number of rows.
	Head(ctx context.Context, id string) (int64, error)
	// Scan returns at most max posts from position from, in order. A
	// post's Position is where it was stored. A row that does not decode
	// is skipped and counted, never an error, so the Positions of the
	// posts after it are still right.
	Scan(ctx context.Context, id string, from int64, max int) ([]Post, error)
	// Append stores the posts in order and answers the position of the
	// first. The stored row carries the writer's stamp (By), whatever the
	// post said.
	Append(ctx context.Context, id string, posts []Post) (first int64, err error)
	// Wait returns when rows may have landed at or after position from, or
	// after d, whichever comes first. It returns nil in both cases: a
	// caller always scans next. An adapter with no doorbell waits for a
	// poll interval of its own, at most d. It returns ctx.Err() when ctx
	// ends.
	Wait(ctx context.Context, id string, from int64, d time.Duration) error
}

// Slack is the part of the Slack Web API the bridge uses, for the one
// workspace and the one bot.
type Slack interface {
	// Channel answers what conversations.info says. ErrNotFound when
	// Slack has no such channel (or the bot cannot see it).
	Channel(ctx context.Context, id string) (Channel, error)
	// Post sends a message and answers its ts. ErrRateLimited carries the
	// Retry-After. ErrRejected: Slack refused this message for good.
	Post(ctx context.Context, m OutMessage) (ts string, err error)
	// Update replaces the message ts of m.Channel with m. It leaves the
	// name and the picture of the author as they are.
	Update(ctx context.Context, ts string, m OutMessage) error
	// History answers the top-level messages of a channel with a ts after
	// after ("" = from the start), oldest first, at most max. A message
	// that is a thread reply is not in it.
	History(ctx context.Context, channel, after string, max int) ([]Message, error)
	// Replies answers the replies of one thread with a ts after after,
	// oldest first, at most max. The root message is not in it.
	Replies(ctx context.Context, channel, threadTS, after string, max int) ([]Message, error)
	// UserHandle answers the name a user shows: the display name, else the
	// real name, else the user id.
	UserHandle(ctx context.Context, user string) (string, error)
	// BotUser answers the user id of the bridge's own bot.
	BotUser(ctx context.Context) (string, error)
	// Team answers the id of the workspace (auth.test).
	Team(ctx context.Context) (string, error)
}

// Journal is the bridge's own memory: one append-only log of rows (SPEC
// §4.4). It is the only state the bridge keeps.
type Journal interface {
	// Load reads every row, in the order they were recorded, and gives
	// each to each, one at a time: the caller keeps what it needs, so a
	// long journal is never held in memory whole. A row it cannot decode
	// is skipped. When each answers an error, Load stops reading and
	// answers that error.
	Load(ctx context.Context, each func(JournalEntry) error) error
	// Record appends the entries in order, all or none of them visible to
	// a later Load after a crash is not promised: callers write them in
	// one call so that a pair and its cursor go together when the store
	// can do it.
	Record(ctx context.Context, entries []JournalEntry) error
}

// Enroller registers a public key with a single-use enrollment URL (SPEC
// §5).
type Enroller interface {
	// Enroll registers publicKey with the capabilities caps and answers
	// the name of the identity that holds it. It fails when the URL is
	// spent or not valid; the URL cannot be used again.
	Enroll(ctx context.Context, enrollURL string, publicKey []byte, caps []string) (username string, err error)
}

// KeyStore keeps the identity file: the private key that Enroll made.
type KeyStore interface {
	// Load answers the stored identity, and ok false when there is none.
	Load(ctx context.Context) (identity []byte, ok bool, err error)
	// Save stores the identity so that a later Load answers it. The file
	// is private to the owner.
	Save(ctx context.Context, identity []byte) error
}
