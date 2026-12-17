package core

import (
	"context"
	"errors"
	"time"
)

// This file is the vocabulary and the ports of the gateway (docs/
// SPEC-0002-hosted.md): one service for many organizations, each with its
// own Slack workspace, its own sealed secrets and its own links.

// The states of an organization's record (SPEC-0002 §6).
const (
	OrgConnected = "connected"
	// OrgPaused: the directory refuses the bridge's seat while its sponsor
	// has not signed in (sponsor_inactive). The worker tries again; the
	// state goes back to connected by itself when the directory accepts
	// the seat, or at once when an admin reconnects.
	OrgPaused       = "paused"
	OrgDisconnected = "disconnected"
)

// The reasons of a paused or disconnected state that are words of the
// plugin (GET /v1/plugin names them). A disconnected state after a Slack
// revocation has a sentence as reason instead.
const (
	ReasonSponsorInactive = "sponsor_inactive"
	ReasonBridgeRemoved   = "bridge_removed"
)

// Sponsorless is how a page names the sponsor when the record does not.
const Sponsorless = "the admin who connected Slack"

// The states of a stored link. The worker reports them; a link starts
// pending.
const (
	LinkPending = "pending"
	LinkRunning = "running"
	LinkRefused = "refused"
)

// BridgePrefix starts the name of the service identity that home adds to
// an organization for the gateway (SPEC-0002 §4).
const BridgePrefix = "slack-gateway"

// BridgeUsername answers the name of an organization's slack-gateway that
// home asks for: the prefix and the tenant's slug. A statefs username is
// global: an identity that has a seat in one tenant cannot be given
// credentials by another, so every organization needs a name of its own
// (SPEC-0002 §10).
func BridgeUsername(tenantSlug string) string { return BridgePrefix + "-" + tenantSlug }

// BridgeNames answers the names an organization's slack-gateway may have:
// BridgeUsername, and, in a self-service organization (one an account
// made, as statefs.io makes every organization), the name the directory
// gives it instead: <slug>.slack-gateway-<slug> (SPEC-0002 §4, §10).
func BridgeNames(tenantSlug string) []string {
	name := BridgeUsername(tenantSlug)
	return []string{name, tenantSlug + "." + name}
}

// Org is one organization's connection to one Slack workspace. The three
// Sealed fields are sealed values (Sealer); nothing else in the record is
// secret.
type Org struct {
	// Tenant is the id of the statefs tenant; TenantSlug is its name, the
	// tenant the worker signs in to.
	Tenant, TenantSlug string
	// TeamID, TeamName and BotUserID say what Slack answered at connect.
	TeamID, TeamName, BotUserID string
	// SealedBotToken, SealedAppToken and SealedIdentity are the xoxb- token,
	// the xapp- token and the identity file of slack-gateway, sealed.
	SealedBotToken, SealedAppToken, SealedIdentity []byte
	// State is OrgConnected or OrgDisconnected. Reason says why an
	// organization is disconnected, in plain words ("" when connected).
	State, Reason        string
	CreatedBy            string
	CreatedAt, UpdatedAt time.Time
}

// HTTPEvents tells that Slack sends this organization's events to the
// gateway over HTTPS (an organization that Add to Slack installed): it
// holds no app-level token, and its bridge reads the inbox. An
// organization with its own app (SPEC-0002) holds an app-level token and
// keeps Socket Mode.
func (o Org) HTTPEvents() bool { return len(o.SealedAppToken) == 0 }

// LinkRecord is a stored link: one statefs conversation shown in one
// Slack channel.
type LinkRecord struct {
	Tenant, Conversation, ConversationID, Channel, ChannelName string
	Kinds                                                      []string
	CreatedBy                                                  string
	CreatedAt                                                  time.Time
	// State is LinkPending, LinkRunning or LinkRefused, and Reason the
	// refusal's word (Reason of a link check); the worker writes both.
	State, Reason string
}

// Link answers the link as the runner takes it.
func (r LinkRecord) Link() Link {
	return Link{Conversation: r.Conversation, ConversationID: r.ConversationID, Channel: r.Channel, Kinds: r.Kinds}
}

// Principal is who an acting token says it is, once the directory has
// accepted the token.
type Principal struct {
	// Tenant is the tenant id and TenantSlug its name.
	Tenant, TenantSlug string
	Username           string
	IsAdmin            bool
	Caps               []string
}

// Member is one member of a tenant, as the directory lists it to an admin.
type Member struct {
	Username, Kind string
	IsAdmin        bool
}

// BridgeKey is a new key of an organization's slack-gateway. It is made
// before the enrollment, which answers the name of the identity that
// holds it; only then can the identity file be written.
type BridgeKey interface {
	// PublicKey answers the raw 32-byte Ed25519 public key.
	PublicKey() []byte
	// Identity answers the identity file that signs as username with this
	// key. The file holds the private key.
	Identity(username string) ([]byte, error)
}

// TeamInfo is what Slack says about the workspace of a pair of tokens.
type TeamInfo struct {
	TeamID, TeamName, BotUserID string
}

// Errors of the gateway ports. Adapters wrap them with detail; callers
// test with errors.Is.
var (
	// ErrNotAdmin: the token is valid but is not an admin seat with the
	// manage capability.
	ErrNotAdmin = errors.New("not an admin with the manage capability")
	// ErrUnauthorized: the token is missing, expired or not valid.
	ErrUnauthorized = errors.New("the token is not valid")
	// ErrTokenInvalid: Slack did not accept a token.
	ErrTokenInvalid = errors.New("a Slack token is not valid")
	// ErrSocketModeOff: the app-level token cannot open Socket Mode.
	ErrSocketModeOff = errors.New("Socket Mode is off for the Slack app")
	// ErrEnrollFailed: the directory refused the enrollment URL of
	// slack-gateway (it is spent, expired or not valid).
	ErrEnrollFailed = errors.New("the enrollment URL was refused")
	// ErrBridgeMember: the organization has no member that is the
	// plugin's (a service named by BridgeNames), or the enrollment URL was
	// minted for another identity. The text says which, in plain words.
	ErrBridgeMember = errors.New("not the plugin's member")
	// ErrSponsorInactive: the directory answered 403 sponsor_inactive to the
	// bridge's token exchange or ticket: the admin who sponsors the bridge's
	// seat has not signed in within the directory's sponsor_max_idle. It is
	// not final: the seat works again after the sponsor's next sign-in.
	ErrSponsorInactive = errors.New("the sponsor of the bridge's seat has not signed in")
	// ErrBridgeRemoved: the directory says the bridge's seat is gone
	// (403 seat_retired): its sponsor was removed, and the seat went with
	// it. Only a Reconnect brings it back.
	ErrBridgeRemoved = errors.New("the bridge's seat was removed")
	// ErrAuthRevoked: Slack says the token was revoked or the app was
	// removed from the workspace.
	ErrAuthRevoked = errors.New("the Slack tokens were revoked")
	// ErrTeamTaken: the Slack workspace is joined to another organization.
	ErrTeamTaken = errors.New("the Slack workspace is joined to another organization")
	// ErrChannelTaken: the Slack channel or the conversation is in another
	// link of the organization.
	ErrChannelTaken = errors.New("the Slack channel or the conversation is in another link")
	// ErrNotConnected: the organization has no Slack connection.
	ErrNotConnected = errors.New("the organization is not connected to Slack")
	// ErrBadInput: a request that cannot be right; the text says what.
	ErrBadInput = errors.New("bad input")
	// ErrTooManyLinks: the organization has as many links as it may have
	// (LinkAdmin.WithMaxLinks).
	ErrTooManyLinks = errors.New("the organization has as many links as it may have")
)

// Orgs is the gateway's store: one record for each organization and its
// links (SPEC-0002 §2, §6).
type Orgs interface {
	// Put inserts the record, or replaces the record of the same tenant. It
	// keeps the links of a replaced record. It answers ErrTeamTaken when
	// the workspace is in the record of another tenant.
	Put(ctx context.Context, o Org) error
	// Get answers the record of a tenant, or ErrNotFound.
	Get(ctx context.Context, tenant string) (Org, error)
	// ByTeam answers the record of a Slack workspace, or ErrNotFound.
	ByTeam(ctx context.Context, teamID string) (Org, error)
	// SetStateIf changes the state and the reason of a record without
	// touching the rest, in one step and only while the record still holds
	// the sealed tokens and identity that the caller's bridge ran with: a
	// record that an admin replaced (new tokens, or a new identity by
	// Reconnect) in the meantime is left alone. It answers ErrNotFound for
	// an unknown tenant and for a record with other secrets.
	SetStateIf(ctx context.Context, tenant string, sealedBot, sealedApp, sealedIdentity []byte, state, reason string) error
	// Delete removes the record and its links for good. It answers nil for
	// an unknown tenant.
	Delete(ctx context.Context, tenant string) error
	// PutLink inserts a link or replaces the link of the same conversation.
	// It answers ErrNotFound when the organization has no record, and
	// ErrChannelTaken when the channel is in the link of another
	// conversation of the same organization.
	PutLink(ctx context.Context, l LinkRecord) error
	// SetLinkState records what the worker found for a link. It answers
	// ErrNotFound for an unknown link.
	SetLinkState(ctx context.Context, tenant, conversation, state, reason string) error
	// DeleteLink removes one link. It answers nil for an unknown link.
	DeleteLink(ctx context.Context, tenant, conversation string) error
	// Links answers the links of a tenant, ordered by conversation.
	Links(ctx context.Context, tenant string) ([]LinkRecord, error)
	// All answers every record, ordered by tenant.
	All(ctx context.Context) ([]Org, error)
	// Watch answers a channel of the tenant ids whose record or links
	// changed (and of deleted tenants). Events may repeat and may merge;
	// none is lost for good, because an adapter that can miss one also
	// sends every tenant again from time to time. The channel closes when
	// ctx ends.
	Watch(ctx context.Context) (<-chan string, error)
}

// The fields of an organization's record that hold a sealed value. A
// sealed value is bound to its tenant and its field (Sealer).
const (
	FieldBotToken = "bot_token"
	FieldAppToken = "app_token"
	FieldIdentity = "identity"
	// FieldEnrollURL is the sealed enrollment URL of a pending install.
	FieldEnrollURL = "enroll_url"
	// FieldOAuthCode is the sealed code of Slack's callback, which a
	// pending install keeps until the admin finishes it.
	FieldOAuthCode = "oauth_code"
)

// Sealer keeps a secret at rest: Seal makes a value that only Open
// reads. Open reads a value sealed by any key that the Sealer holds.
//
// A sealed value is bound to the tenant and the field it was sealed for:
// Open with another tenant or another field fails, so a value copied to
// another organization's record, or to another field of the same record,
// does not open (SPEC-0002 §7).
type Sealer interface {
	Seal(tenant, field string, plain []byte) ([]byte, error)
	Open(tenant, field string, sealed []byte) ([]byte, error)
}

// Admins checks the acting token of a request with the directory, and
// reads the tenant's members with it.
type Admins interface {
	// Verify answers who the token is. It answers ErrUnauthorized for a
	// token that the directory does not accept, and ErrNotAdmin for a
	// valid token that is not an admin seat with the manage capability.
	Verify(ctx context.Context, bearer string) (Principal, error)
	// Members answers the live members of the token's own tenant, as the
	// directory lists them to an admin seat with manage. It answers
	// ErrUnauthorized and ErrNotAdmin as Verify does.
	Members(ctx context.Context, bearer string) ([]Member, error)
}

// KeyRevoker revokes the old key of the bridge's member after a Reconnect.
type KeyRevoker interface {
	// Revoke asks the directory, with the admin's token, to revoke the
	// public key of identity (an identity file), so that the key no longer
	// signs in. A key that the directory no longer holds is not an error.
	// It answers an error when the directory does not let the token do it.
	Revoke(ctx context.Context, bearer string, identity []byte) error
}

// SlackCheck asks Slack about the tokens of an organization before they
// are stored (SPEC-0002 §3).
type SlackCheck interface {
	// Check answers the workspace and the bot of a pair of tokens. It
	// answers ErrTokenInvalid when Slack refuses a token, and
	// ErrSocketModeOff when the app-level token cannot open Socket Mode.
	// It never logs or returns a token.
	Check(ctx context.Context, botToken, appToken string) (TeamInfo, error)
	// CheckBot answers the workspace and the bot of a bot token alone: the
	// check of an organization that Add to Slack installed, which holds no
	// app-level token. It answers ErrTokenInvalid when Slack refuses the
	// token.
	CheckBot(ctx context.Context, botToken string) (TeamInfo, error)
	// BotChannels answers the channels that the bot is in, public and
	// private, with no archived one. It never lists the other channels of
	// the workspace. The private ones are left out when the workspace has
	// not approved the scope for them.
	BotChannels(ctx context.Context, botToken string) ([]Channel, error)
	// Channel answers one channel, as Slack.Channel does.
	Channel(ctx context.Context, botToken, id string) (Channel, error)
}

// This part is Add to Slack (docs/SPEC-0003-add-to-slack.md): the pending
// installs, the inbox of Slack events, and the calls to Slack that the
// install and the events need.

// Errors of Add to Slack.
var (
	// ErrInvalidState: the state of an OAuth callback is unknown, was used
	// or has expired.
	ErrInvalidState = errors.New("the install is unknown, used or expired")
	// ErrOAuthRefused: Slack did not accept the code of the callback.
	ErrOAuthRefused = errors.New("Slack refused the code")
	// ErrBadSignature: a request does not carry a valid Slack signature.
	ErrBadSignature = errors.New("the Slack signature is not valid")
	// ErrFinishExpired: the finish handle of an install is unknown, was
	// used or has expired.
	ErrFinishExpired = errors.New("the install's finish is unknown, used or expired")
	// ErrInstallNotYours: the finish of an install comes from another
	// organization, or from another admin than the one who started it.
	ErrInstallNotYours = errors.New("the install was started by another admin")
	// ErrEnterpriseInstall: Slack answered an Enterprise Grid install for
	// all workspaces; a record holds one workspace.
	ErrEnterpriseInstall = errors.New("an Enterprise Grid install for all workspaces is not supported")
)

// The stages of a pending install. An install waits for Slack's Allow
// first (its key is the hash of the state), and then for the admin's
// finish call (its key is the hash of the finish handle).
const (
	StageAllow  = "allow"
	StageFinish = "finish"
)

// PendingInstall is an install that waits: for the admin's Allow in
// Slack (StageAllow), or, after Slack's callback, for the admin's finish
// call (StageFinish). Only the hash of the state or of the finish handle
// is stored: whoever reads the table cannot go on with an install.
type PendingInstall struct {
	// StateHash is the hex SHA-256 of the state that went to Slack
	// (StageAllow), or of the finish handle that went to home
	// (StageFinish).
	StateHash string
	// Stage is StageAllow or StageFinish.
	Stage string
	// Tenant and TenantSlug name the organization that started it.
	Tenant, TenantSlug string
	// SealedEnrollURL is the enrollment URL of slack-gateway, sealed
	// (FieldEnrollURL).
	SealedEnrollURL []byte
	// SealedCode is Slack's code, sealed (FieldOAuthCode); only an install
	// of StageFinish holds one.
	SealedCode []byte
	// Username is the member the URL is for ("" when home sent none), and
	// Admin the admin who started the install. Only that admin can
	// finish it.
	Username, Admin string
	ExpiresAt       time.Time
}

// Installs holds the pending installs.
type Installs interface {
	// Save stores a pending install. (It is not called Put: the Postgres
	// store implements Orgs and Installs both.)
	Save(ctx context.Context, p PendingInstall) error
	// Take answers the pending install of this stage with this hash and
	// deletes it in the same step, so that it can be taken once. It
	// answers ErrNotFound for an unknown hash, and for a hash of the other
	// stage (which it leaves in place). It answers an install that has
	// expired too (the caller checks ExpiresAt): an expired install is
	// gone after the call.
	Take(ctx context.Context, stage, stateHash string) (PendingInstall, error)
	// Prune deletes the installs that expired before now, and answers how
	// many.
	Prune(ctx context.Context, now time.Time) (int, error)
}

// InboxEvent is one event of Slack that waits for the worker.
type InboxEvent struct {
	// EventID is Slack's id of the event; it is unique in the inbox.
	EventID string
	// Tenant and Team name the organization that the event is for.
	Tenant, Team string
	// Payload is the body of Slack's event_callback.
	Payload    []byte
	ReceivedAt time.Time
}

// InboxRow is a stored InboxEvent.
type InboxRow struct {
	ID int64
	InboxEvent
}

// Inbox holds the events that Slack sent over HTTPS until the worker has
// handled them.
type Inbox interface {
	// Add stores an event. It answers added false, and stores nothing,
	// when the inbox already holds an event with this id.
	Add(ctx context.Context, e InboxEvent) (added bool, err error)
	// Next answers up to limit rows of the tenant, oldest first.
	Next(ctx context.Context, tenant string, limit int) ([]InboxRow, error)
	// Done deletes a handled row. It answers nil for a row that is gone.
	Done(ctx context.Context, id int64) error
	// Drop deletes every row received before cutoff, and answers how many.
	Drop(ctx context.Context, cutoff time.Time) (int, error)
	// Clear deletes every row of the tenant, and answers how many. A new
	// install clears the rows of the one before it.
	Clear(ctx context.Context, tenant string) (int, error)
	// Wait returns when a row may have been added for the tenant, after
	// d, or when ctx ends (and then answers ctx.Err()). A wake may be
	// spurious and may be missed: the caller reads with Next after every
	// return.
	Wait(ctx context.Context, tenant string, d time.Duration) error
}

// OAuthGrant is what Slack answers to the code of an install.
type OAuthGrant struct {
	TeamID, TeamName, BotUserID string
	// BotToken is the xoxb- token of the workspace. It is never logged.
	BotToken string
	Scopes   []string
	// Enterprise is set for an Enterprise Grid install for all
	// workspaces. The grant holds a bot token, and the core refuses it
	// and revokes the token.
	Enterprise bool
}

// SlackOAuth is the statefs Slack app's side of Add to Slack: the address
// of Slack's Allow page, the exchange of the code, and the check of the
// signature of an event.
type SlackOAuth interface {
	// AuthorizeURL answers the address of Slack's Allow page for a state,
	// with the app's client id, scopes and redirect address.
	AuthorizeURL(state string) string
	// Exchange changes the code of a callback for the workspace's bot
	// token. It answers ErrOAuthRefused when Slack does not accept the
	// code. It never logs or returns the client secret.
	Exchange(ctx context.Context, code string) (OAuthGrant, error)
	// VerifyEvent checks Slack's signature (v0, HMAC-SHA256 of
	// "v0:<timestamp>:<body>") of a request: the timestamp may differ
	// from now by at most 5 minutes, and the compare takes constant time.
	// It answers ErrBadSignature otherwise.
	VerifyEvent(body []byte, timestamp, signature string, now time.Time) error
	// Revoke gives a bot token back to Slack (auth.revoke), so that it no
	// longer works. A token that Slack no longer holds is not an error.
	// An error never holds the token.
	Revoke(ctx context.Context, botToken string) error
}
