package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Connect joins an organization to a Slack workspace (SPEC-0002 §3): it
// checks the two Slack tokens, checks that the organization has the
// plugin's member, makes and enrolls the key of that member, seals
// everything and stores it.
type Connect struct {
	orgs   Orgs
	sealer Sealer
	check  SlackCheck
	admins Admins
	enroll Enroller
	newKey func() (BridgeKey, error)
	clock  Clock
	revoke KeyRevoker
}

// NewConnect builds Connect. admins reads the organization's members with
// the admin's token; enroll enrolls a key at the directory and answers the
// name of the identity that holds it; newKey makes a new key of
// slack-gateway.
func NewConnect(orgs Orgs, sealer Sealer, check SlackCheck, admins Admins, enroll Enroller, newKey func() (BridgeKey, error), clock Clock) *Connect {
	return &Connect{orgs: orgs, sealer: sealer, check: check, admins: admins, enroll: enroll, newKey: newKey, clock: clock}
}

// ConnectRequest is what an admin sends to connect.
type ConnectRequest struct {
	BotToken, AppToken, EnrollURL string
	// Username is the name of the plugin's member that home's addMember
	// answered (SPEC-0002 §4). It is optional; when given, the enrollment
	// URL must be for that member.
	Username string
	// Bearer is the admin's acting token. Connect uses it once, to read
	// the organization's members, and never stores it.
	Bearer string
}

// Connect connects the admin's organization. The order matters: the
// tokens are checked first, so a typo costs nothing; the workspace is
// checked next, so an organization cannot take another's; then the
// plugin's member, so a missing one spends nothing; the enrollment URL,
// which can be used once, is used last before the store.
//
// The name of the member is not fixed: in a self-service organization the
// directory names it <slug>.slack-gateway-<slug> (BridgeNames). Connect
// takes the name that the enrollment answers, when it is a service member
// of this organization with one of those names, and writes the identity
// file for it.
//
// A repeat for the same organization replaces its record (the way to give
// new tokens, or to connect again after a revocation) and keeps its links.
func (c *Connect) Connect(ctx context.Context, who Principal, req ConnectRequest) (Org, error) {
	req.BotToken, req.AppToken, req.EnrollURL, req.Username = strings.TrimSpace(req.BotToken), strings.TrimSpace(req.AppToken), strings.TrimSpace(req.EnrollURL), strings.TrimSpace(req.Username)
	names := BridgeNames(who.TenantSlug)
	switch {
	case !strings.HasPrefix(req.BotToken, "xoxb-"):
		return Org{}, fmt.Errorf("%w: the bot token starts with xoxb-", ErrTokenInvalid)
	case !strings.HasPrefix(req.AppToken, "xapp-"):
		return Org{}, fmt.Errorf("%w: the app-level token starts with xapp-", ErrTokenInvalid)
	case req.EnrollURL == "":
		return Org{}, fmt.Errorf("%w: enroll_url is required", ErrBadInput)
	case req.Username != "" && !slices.Contains(names, req.Username):
		return Org{}, fmt.Errorf("%w: username %q is not the plugin's member: %s", ErrBadInput, req.Username, strings.Join(names, " or "))
	}
	if req.Username != "" {
		names = []string{req.Username}
	}

	team, err := c.check.Check(ctx, req.BotToken, req.AppToken)
	if err != nil {
		return Org{}, err
	}
	taken, err := c.orgs.ByTeam(ctx, team.TeamID)
	switch {
	case err == nil && taken.Tenant != who.Tenant:
		return Org{}, ErrTeamTaken
	case err != nil && !errors.Is(err, ErrNotFound):
		return Org{}, fmt.Errorf("look up the workspace: %w", err)
	}

	members, err := c.admins.Members(ctx, req.Bearer)
	if err != nil {
		return Org{}, fmt.Errorf("read the organization's members: %w", err)
	}
	if bridgeOf(members, names) == "" {
		return Org{}, fmt.Errorf("%w: the organization has no service member %s; add it (kind service), mint its enrollment URL, and connect again",
			ErrBridgeMember, strings.Join(names, " or "))
	}

	_, identity, err := enrollBridge(ctx, c.enroll, c.newKey, req.EnrollURL, names, members)
	if err != nil {
		return Org{}, err
	}

	org := Org{
		Tenant: who.Tenant, TenantSlug: who.TenantSlug,
		TeamID: team.TeamID, TeamName: team.TeamName, BotUserID: team.BotUserID,
		State: OrgConnected, CreatedBy: who.Username,
	}
	for _, s := range []struct {
		dst   *[]byte
		field string
		plain []byte
	}{
		{&org.SealedBotToken, FieldBotToken, []byte(req.BotToken)},
		{&org.SealedAppToken, FieldAppToken, []byte(req.AppToken)},
		{&org.SealedIdentity, FieldIdentity, identity},
	} {
		if *s.dst, err = c.sealer.Seal(org.Tenant, s.field, s.plain); err != nil {
			return Org{}, fmt.Errorf("seal: %w", err)
		}
	}
	if err := c.orgs.Put(ctx, org); err != nil {
		return Org{}, err
	}
	return c.orgs.Get(ctx, who.Tenant)
}

// enrollBridge makes a new key for slack-gateway, enrolls it with the
// enrollment URL, and writes the identity file for the name that the
// directory answered. Connect, Reconnect and the install of Add to Slack
// share it, so that the three apply the same rules: the URL is for a
// service member of the organization with one of names. members are the
// organization's members as the directory lists them to the admin; nil
// when the caller has no admin token (the callback of an install), and
// then only the name is checked.
func enrollBridge(ctx context.Context, enroll Enroller, newKey func() (BridgeKey, error), enrollURL string, names []string, members []Member) (username string, identity []byte, err error) {
	key, err := newKey()
	if err != nil {
		return "", nil, fmt.Errorf("make the key: %w", err)
	}
	username, err = enroll.Enroll(ctx, enrollURL, key.PublicKey(), []string{"read", "write"})
	switch {
	case errors.Is(err, ErrBadInput):
		return "", nil, err // the URL itself is wrong: nothing was sent
	case err != nil:
		return "", nil, fmt.Errorf("%w: %v", ErrEnrollFailed, err)
	case (members != nil && bridgeOf(members, []string{username}) == "") || !slices.Contains(names, username):
		return "", nil, fmt.Errorf("%w: the enrollment URL was minted for %q, not for the plugin's member %s; revoke the new key of %q in the console, and mint the URL for the plugin's member",
			ErrBridgeMember, username, strings.Join(names, " or "), username)
	}
	identity, err = key.Identity(username)
	if err != nil {
		return "", nil, fmt.Errorf("write the identity file: %w", err)
	}
	return username, identity, nil
}

// bridgeOf answers the name of the first service member with one of the
// names, or "" when there is none. The directory lists the members of the
// admin's own tenant only, so a member found here is seated in this
// organization.
func bridgeOf(members []Member, names []string) string {
	for _, m := range members {
		if m.Kind == "service" && slices.Contains(names, m.Username) {
			return m.Username
		}
	}
	return ""
}

// Disconnect ends every link of the organization and deletes its record
// and its sealed secrets for good (SPEC-0002 §3, §7). It answers nil when
// there is nothing to delete.
func (c *Connect) Disconnect(ctx context.Context, who Principal) error {
	return c.orgs.Delete(ctx, who.Tenant)
}

// LinkAdmin is what an admin does with links, and the state that the
// admin's page shows (SPEC-0002 §3).
type LinkAdmin struct {
	orgs     Orgs
	sealer   Sealer
	check    SlackCheck
	clock    Clock
	maxLinks int
}

// DefaultMaxLinks is how many links an organization may have unless
// WithMaxLinks says otherwise. Every link is work for the one worker that
// all organizations share (SPEC-0002 §10).
const DefaultMaxLinks = 50

// NewLinkAdmin builds LinkAdmin.
func NewLinkAdmin(orgs Orgs, sealer Sealer, check SlackCheck, clock Clock) *LinkAdmin {
	return &LinkAdmin{orgs: orgs, sealer: sealer, check: check, clock: clock, maxLinks: DefaultMaxLinks}
}

// WithMaxLinks sets how many links an organization may have (n > 0), and
// answers a.
func (a *LinkAdmin) WithMaxLinks(n int) *LinkAdmin {
	if n > 0 {
		a.maxLinks = n
	}
	return a
}

// MaxLinks answers how many links an organization may have.
func (a *LinkAdmin) MaxLinks() int { return a.maxLinks }

// Status is the organization's state for GET /v1/slack.
type Status struct {
	Connected bool
	Org       Org
	Links     []LinkRecord
}

// Status answers the organization's record and links. An organization
// with no record is not connected.
func (a *LinkAdmin) Status(ctx context.Context, tenant string) (Status, error) {
	org, err := a.orgs.Get(ctx, tenant)
	if errors.Is(err, ErrNotFound) {
		return Status{}, nil
	}
	if err != nil {
		return Status{}, err
	}
	links, err := a.orgs.Links(ctx, tenant)
	if err != nil {
		return Status{}, err
	}
	return Status{Connected: org.State == OrgConnected || org.State == OrgPaused, Org: org, Links: links}, nil
}

// connected answers the record of a connected organization. A paused one
// is still joined to Slack: only the bridge's seat waits for its sponsor.
func (a *LinkAdmin) connected(ctx context.Context, tenant string) (Org, error) {
	org, err := a.orgs.Get(ctx, tenant)
	if errors.Is(err, ErrNotFound) {
		return Org{}, ErrNotConnected
	}
	if err != nil {
		return Org{}, err
	}
	if org.State != OrgConnected && org.State != OrgPaused {
		return Org{}, ErrNotConnected
	}
	return org, nil
}

// botToken opens the bot token of a connected organization, for one call.
func (a *LinkAdmin) botToken(ctx context.Context, tenant string) (string, error) {
	org, err := a.connected(ctx, tenant)
	if err != nil {
		return "", err
	}
	bot, err := a.sealer.Open(org.Tenant, FieldBotToken, org.SealedBotToken)
	if err != nil {
		return "", fmt.Errorf("open the bot token: %w", err)
	}
	return string(bot), nil
}

// Channels answers the channels of the organization's workspace that the
// bot is in and that can be linked.
func (a *LinkAdmin) Channels(ctx context.Context, tenant string) ([]Channel, error) {
	bot, err := a.botToken(ctx, tenant)
	if err != nil {
		return nil, err
	}
	chans, err := a.check.BotChannels(ctx, bot)
	return slices.DeleteFunc(chans, func(ch Channel) bool { return LinkableChannel(ch) != nil }), err
}

// linkable answers a channel that a link may name. A public channel that the
// bot is not in is one: the worker joins it, or says not_member.
func (a *LinkAdmin) linkable(ctx context.Context, tenant, id string) (Channel, error) {
	bot, err := a.botToken(ctx, tenant)
	if err != nil {
		return Channel{}, err
	}
	ch, err := a.check.Channel(ctx, bot, id)
	if err != nil {
		return Channel{}, err
	}
	if err := LinkableChannel(ch); err != nil && (ch.Private || !errors.Is(err, ErrNotMember)) {
		return Channel{}, fmt.Errorf("%w: %s cannot be linked: %w", ErrNotFound, id, err)
	}
	return ch, nil
}

// Add stores a link of a conversation (by name) and a Slack channel (by
// id). The channel must be one that the bot can see. The worker
// checks the rest and reports the state. Adding the link of a
// conversation again replaces it.
func (a *LinkAdmin) Add(ctx context.Context, who Principal, conversation, channel string, kinds []string) (LinkRecord, error) {
	return a.AddByID(ctx, who, conversation, "", channel, kinds)
}

// maxConversationID bounds the namespace id of a link.
const maxConversationID = 200

// AddByID is Add with the conversation's namespace id too ("" for none).
// home picks a statefs channel by its display name, and two channels can
// have one name; with the id, the worker checks the link by the id, and
// refuses it (conversation_mismatch) when the id's name is not
// conversation.
func (a *LinkAdmin) AddByID(ctx context.Context, who Principal, conversation, conversationID, channel string, kinds []string) (LinkRecord, error) {
	conversation, conversationID, channel = strings.TrimSpace(conversation), strings.TrimSpace(conversationID), strings.TrimSpace(channel)
	if conversation == "" || channel == "" || strings.ContainsAny(channel, " \t") {
		return LinkRecord{}, fmt.Errorf("%w: conversation and channel (an id such as C0123456789) are required", ErrBadInput)
	}
	if len(conversationID) > maxConversationID || strings.ContainsFunc(conversationID, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return LinkRecord{}, fmt.Errorf("%w: conversation_id is the namespace id of the statefs channel, with no spaces", ErrBadInput)
	}
	for _, k := range kinds {
		if k != "all" && !IsPostKind(k) {
			return LinkRecord{}, fmt.Errorf("%w: %q is not \"all\" or a post kind", ErrBadInput, k)
		}
	}
	found, err := a.linkable(ctx, who.Tenant, channel)
	if err != nil {
		return LinkRecord{}, err
	}
	existing, err := a.orgs.Links(ctx, who.Tenant)
	if err != nil {
		return LinkRecord{}, err
	}
	replaces := false
	for _, l := range existing {
		if l.Conversation == conversation && l.ConversationID == conversationID && l.Channel == channel && slices.Equal(l.Kinds, kinds) {
			return l, nil // nothing to change: the worker's word on it stands
		}
		replaces = replaces || l.Conversation == conversation
	}
	if !replaces && len(existing) >= a.maxLinks {
		return LinkRecord{}, fmt.Errorf("%w (%d); remove a link first", ErrTooManyLinks, a.maxLinks)
	}
	rec := LinkRecord{
		Tenant: who.Tenant, Conversation: conversation, ConversationID: conversationID, Channel: channel, ChannelName: found.Name,
		Kinds: kinds, CreatedBy: who.Username, CreatedAt: a.clock.Now(), State: LinkPending,
	}
	if err := a.orgs.PutLink(ctx, rec); err != nil {
		return LinkRecord{}, err
	}
	return rec, nil
}

// Remove ends the link of a conversation.
func (a *LinkAdmin) Remove(ctx context.Context, who Principal, conversation string) error {
	return a.orgs.DeleteLink(ctx, who.Tenant, conversation)
}

// AwaitLink waits, up to d, for the worker to report the state of a
// link, and answers the link as it is then. A link still pending after d
// is answered as it is.
func (a *LinkAdmin) AwaitLink(ctx context.Context, tenant, conversation string, d time.Duration) (LinkRecord, error) {
	deadline := a.clock.Now().Add(d)
	for {
		links, err := a.orgs.Links(ctx, tenant)
		if err != nil {
			return LinkRecord{}, err
		}
		found := false
		for _, l := range links {
			if l.Conversation != conversation {
				continue
			}
			found = true
			if l.State != LinkPending || !a.clock.Now().Before(deadline) {
				return l, nil
			}
		}
		if !found {
			return LinkRecord{}, ErrNotFound
		}
		if err := a.clock.Sleep(ctx, 200*time.Millisecond); err != nil {
			return LinkRecord{}, err
		}
	}
}

// WithRevoker sets the port that revokes the old key at Reconnect. Without
// one, the old key stays until the member is removed.
func (c *Connect) WithRevoker(r KeyRevoker) *Connect {
	c.revoke = r
	return c
}

// ReconnectRequest is what an admin sends to take over the connection.
type ReconnectRequest struct {
	// EnrollURL is a fresh enrollment URL of the plugin's member, made by
	// the calling admin. Username is the member's name, as in
	// ConnectRequest. Bearer is the admin's acting token.
	EnrollURL, Username, Bearer string
}

// Reconnected is what Reconnect answers.
type Reconnected struct {
	Org Org
	// OldKeyRevoked tells that the directory revoked the old key. When it
	// is false the old key stays until the member is removed.
	OldKeyRevoked bool
}

// Reconnect lets the calling admin take over the organization's Slack
// connection (SPEC-0002 §3). In a self-service organization the bridge's
// seat is sponsored by the admin whose enrollment made it, and the
// directory refuses the seat while that admin has not signed in. Reconnect
// enrolls a new key for the member with a fresh enrollment of the calling
// admin, which makes that admin the new sponsor, replaces the sealed
// identity, and keeps the Slack tokens and the links. It works for an
// organization that is connected, paused or disconnected, and for no other.
//
// The order is that of Connect: the stored tokens are checked with Slack
// first (so that an organization whose tokens were revoked is told to
// connect again, and no enrollment URL is spent), then the plugin's
// member, then the enrollment. The record is replaced last, so a failure
// leaves it as it was. Both tokens are sealed again, so that a bridge that
// still runs with the old record cannot write its late state over the new
// one (Orgs.SetStateIf). The old key is revoked after the store, and only
// when a KeyRevoker is set; a failure to revoke does not undo the
// reconnect.
func (c *Connect) Reconnect(ctx context.Context, who Principal, req ReconnectRequest) (Reconnected, error) {
	req.EnrollURL, req.Username = strings.TrimSpace(req.EnrollURL), strings.TrimSpace(req.Username)
	names := BridgeNames(who.TenantSlug)
	switch {
	case req.EnrollURL == "":
		return Reconnected{}, fmt.Errorf("%w: enroll_url is required", ErrBadInput)
	case req.Username != "" && !slices.Contains(names, req.Username):
		return Reconnected{}, fmt.Errorf("%w: username %q is not the plugin's member: %s", ErrBadInput, req.Username, strings.Join(names, " or "))
	}
	if req.Username != "" {
		names = []string{req.Username}
	}

	// The admin check comes first, with the same call as Connect: the
	// directory answers only an admin seat with the manage capability.
	members, err := c.admins.Members(ctx, req.Bearer)
	if err != nil {
		return Reconnected{}, fmt.Errorf("read the organization's members: %w", err)
	}
	org, err := c.orgs.Get(ctx, who.Tenant)
	switch {
	case errors.Is(err, ErrNotFound):
		return Reconnected{}, fmt.Errorf("%w: connect Slack first", ErrNotConnected)
	case err != nil:
		return Reconnected{}, err
	}

	bot, err := c.sealer.Open(org.Tenant, FieldBotToken, org.SealedBotToken)
	if err != nil {
		return Reconnected{}, fmt.Errorf("open the bot token: %w", err)
	}
	// An organization that Add to Slack installed has no app-level token:
	// only its bot token is checked, and it stays without one.
	var app []byte
	if !org.HTTPEvents() {
		if app, err = c.sealer.Open(org.Tenant, FieldAppToken, org.SealedAppToken); err != nil {
			return Reconnected{}, fmt.Errorf("open the app token: %w", err)
		}
	}
	oldIdentity, err := c.sealer.Open(org.Tenant, FieldIdentity, org.SealedIdentity)
	if err != nil {
		return Reconnected{}, fmt.Errorf("open the identity: %w", err)
	}
	var team TeamInfo
	if org.HTTPEvents() {
		team, err = c.check.CheckBot(ctx, string(bot))
	} else {
		team, err = c.check.Check(ctx, string(bot), string(app))
	}
	switch {
	case err != nil:
		return Reconnected{}, fmt.Errorf("the stored Slack tokens do not work any more; connect again with new tokens: %w", err)
	case team.TeamID != org.TeamID:
		return Reconnected{}, fmt.Errorf("%w: the stored Slack tokens are for another workspace than the one connected; connect again", ErrTokenInvalid)
	}

	if bridgeOf(members, names) == "" {
		return Reconnected{}, fmt.Errorf("%w: the organization has no service member %s; add it (kind service), mint its enrollment URL, and reconnect",
			ErrBridgeMember, strings.Join(names, " or "))
	}
	_, identity, err := enrollBridge(ctx, c.enroll, c.newKey, req.EnrollURL, names, members)
	if err != nil {
		return Reconnected{}, err
	}

	next := org
	next.State, next.Reason, next.CreatedBy = OrgConnected, "", who.Username
	secrets := []struct {
		dst   *[]byte
		field string
		plain []byte
	}{
		{&next.SealedBotToken, FieldBotToken, bot}, {&next.SealedIdentity, FieldIdentity, identity},
	}
	if !org.HTTPEvents() {
		secrets = append(secrets, struct {
			dst   *[]byte
			field string
			plain []byte
		}{&next.SealedAppToken, FieldAppToken, app})
	}
	for _, s := range secrets {
		if *s.dst, err = c.sealer.Seal(next.Tenant, s.field, s.plain); err != nil {
			return Reconnected{}, fmt.Errorf("seal: %w", err)
		}
	}
	if err := c.orgs.Put(ctx, next); err != nil {
		return Reconnected{}, err
	}
	stored, err := c.orgs.Get(ctx, who.Tenant)
	if err != nil {
		return Reconnected{}, err
	}

	// The old key goes last: a failure here leaves a working connection
	// and one key more than needed, never a connection without a key.
	revoked := c.revoke != nil && c.revoke.Revoke(ctx, req.Bearer, oldIdentity) == nil
	return Reconnected{Org: stored, OldKeyRevoked: revoked}, nil
}
