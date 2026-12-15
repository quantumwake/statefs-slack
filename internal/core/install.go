package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// InstallTTL is how long a pending install waits for the admin's Allow
// (SPEC-0003 §3).
const InstallTTL = 10 * time.Minute

// FinishTTL is how long an install waits for the admin's finish call after
// Slack's callback (SPEC-0003 §3).
const FinishTTL = 5 * time.Minute

// InboxTTL is how long an event may wait in the inbox. The worker drops
// older rows: the catch-up from Slack's history recovers what they held
// (SPEC-0003 §4).
const InboxTTL = 24 * time.Hour

// TokenLen is the length of a state and of a finish handle: 32 random
// bytes in base64url with no padding.
const TokenLen = 43

// WellFormedToken tells if s has the shape of a state or of a finish
// handle: TokenLen characters of base64url. A caller refuses any other
// value before it looks anything up.
func WellFormedToken(s string) bool {
	if len(s) != TokenLen {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// StateHash answers what the store keeps of a state or of a finish
// handle: its hex SHA-256.
func StateHash(state string) string {
	h := sha256.Sum256([]byte(state))
	return hex.EncodeToString(h[:])
}

// Installer is Add to Slack (SPEC-0003 §3), in three steps. Start makes a
// pending install and answers the address of Slack's Allow page. Accept
// takes Slack's callback: it keeps the code, sealed, under a new finish
// handle, and asks Slack nothing. Finish takes the admin's finish call,
// with the admin's own token: only the admin who started the install can
// finish it, and only then is the code changed for the bot token.
//
// The callback has no bearer: whoever clicks Allow comes back with the
// code. If the callback itself changed the code, an admin of one
// organization could send the Allow address to someone of another
// workspace, and one click would join that workspace to the first
// organization. With the finish step, that click ends at a finish that the
// clicker's own token cannot pass.
type Installer struct {
	orgs      Orgs
	sealer    Sealer
	admins    Admins
	enroll    Enroller
	installs  Installs
	inbox     Inbox
	oauth     SlackOAuth
	newKey    func() (BridgeKey, error)
	clock     Clock
	revoke    KeyRevoker
	directory string
	random    func([]byte) error
}

// NewInstaller builds Installer.
func NewInstaller(orgs Orgs, sealer Sealer, admins Admins, enroll Enroller, installs Installs, inbox Inbox, oauth SlackOAuth, newKey func() (BridgeKey, error), clock Clock) *Installer {
	return &Installer{
		orgs: orgs, sealer: sealer, admins: admins, enroll: enroll, installs: installs, inbox: inbox, oauth: oauth, newKey: newKey, clock: clock,
		random: func(b []byte) error { _, err := rand.Read(b); return err },
	}
}

// WithDirectory pins the enrollment URL of an install to the directory at
// url: Start refuses a URL of another scheme or host before it stores
// anything. (The Enroller pins it again when it enrolls.)
func (i *Installer) WithDirectory(directory string) *Installer {
	i.directory = strings.TrimRight(strings.TrimSpace(directory), "/")
	return i
}

// WithRevoker sets the port that revokes the old statefs key when an
// organization installs again, as Reconnect does. Without one, the old key
// stays until the member is removed.
func (i *Installer) WithRevoker(r KeyRevoker) *Installer {
	i.revoke = r
	return i
}

// WithRandom replaces the source of the random bytes of the state and of
// the finish handle (a test).
func (i *Installer) WithRandom(f func([]byte) error) *Installer {
	i.random = f
	return i
}

// InstallRequest is what an admin sends to start an install.
type InstallRequest struct {
	// EnrollURL and Username are as in ConnectRequest.
	EnrollURL, Username string
	// Bearer is the admin's acting token. Start uses it once, to read the
	// organization's members, and never stores it.
	Bearer string
}

// sameOrigin tells if two URLs have the same scheme and host.
func sameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// token answers 32 random bytes in base64url: a state or a finish handle.
func (i *Installer) token() (string, error) {
	raw := make([]byte, 32)
	if err := i.random(raw); err != nil {
		return "", fmt.Errorf("make a random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// Start checks the admin, and the enrollment URL, as Connect does, stores
// a pending install, and answers the address of Slack's Allow page. The
// state in that address is 32 random bytes; the store keeps only its hash.
func (i *Installer) Start(ctx context.Context, who Principal, req InstallRequest) (string, error) {
	req.EnrollURL, req.Username = strings.TrimSpace(req.EnrollURL), strings.TrimSpace(req.Username)
	names := BridgeNames(who.TenantSlug)
	switch {
	case req.EnrollURL == "":
		return "", fmt.Errorf("%w: enroll_url is required", ErrBadInput)
	case req.Username != "" && !slices.Contains(names, req.Username):
		return "", fmt.Errorf("%w: username %q is not the plugin's member: %s", ErrBadInput, req.Username, strings.Join(names, " or "))
	case i.directory != "" && !sameOrigin(req.EnrollURL, i.directory):
		return "", fmt.Errorf("%w: enroll_url is not a URL of this gateway's directory (%s); mint the enrollment URL there and send it as it is", ErrBadInput, i.directory)
	}
	if req.Username != "" {
		names = []string{req.Username}
	}
	members, err := i.admins.Members(ctx, req.Bearer)
	if err != nil {
		return "", fmt.Errorf("read the organization's members: %w", err)
	}
	if bridgeOf(members, names) == "" {
		return "", fmt.Errorf("%w: the organization has no service member %s; add it (kind service), mint its enrollment URL, and start again",
			ErrBridgeMember, strings.Join(names, " or "))
	}
	state, err := i.token()
	if err != nil {
		return "", err
	}
	sealed, err := i.sealer.Seal(who.Tenant, FieldEnrollURL, []byte(req.EnrollURL))
	if err != nil {
		return "", fmt.Errorf("seal: %w", err)
	}
	_, _ = i.installs.Prune(ctx, i.clock.Now()) // the table stays small; a failure here costs nothing
	err = i.installs.Save(ctx, PendingInstall{
		StateHash: StateHash(state), Stage: StageAllow, Tenant: who.Tenant, TenantSlug: who.TenantSlug,
		SealedEnrollURL: sealed, Username: req.Username, Admin: who.Username, ExpiresAt: i.clock.Now().Add(InstallTTL),
	})
	if err != nil {
		return "", fmt.Errorf("store the install: %w", err)
	}
	return i.oauth.AuthorizeURL(state), nil
}

// Cancel takes the pending install of a state away without finishing it
// (the admin pressed Cancel in Slack). It never fails the caller: an
// unknown state is the same as a used one.
func (i *Installer) Cancel(ctx context.Context, state string) {
	if state != "" {
		_, _ = i.installs.Take(ctx, StageAllow, StateHash(state))
	}
}

// Accept takes the callback of Slack's Allow page. The pending install of
// the state is deleted at once, so a state works one time. Accept asks
// Slack nothing: it seals the code for the organization, stores it under a
// new finish handle (32 random bytes, valid FinishTTL, bound to the
// organization and the admin who started the install; the store keeps its
// hash), and answers the handle. ErrInvalidState: the state is unknown,
// used or expired.
func (i *Installer) Accept(ctx context.Context, state, code string) (string, error) {
	if state == "" || code == "" {
		return "", ErrInvalidState
	}
	p, err := i.installs.Take(ctx, StageAllow, StateHash(state))
	switch {
	case errors.Is(err, ErrNotFound):
		return "", ErrInvalidState
	case err != nil:
		return "", fmt.Errorf("take the install: %w", err)
	case !i.clock.Now().Before(p.ExpiresAt):
		return "", ErrInvalidState
	}
	handle, err := i.token()
	if err != nil {
		return "", err
	}
	if p.SealedCode, err = i.sealer.Seal(p.Tenant, FieldOAuthCode, []byte(code)); err != nil {
		return "", fmt.Errorf("seal: %w", err)
	}
	p.StateHash, p.Stage, p.ExpiresAt = StateHash(handle), StageFinish, i.clock.Now().Add(FinishTTL)
	if err := i.installs.Save(ctx, p); err != nil {
		return "", fmt.Errorf("store the finish: %w", err)
	}
	return handle, nil
}

// FinishRequest is what the admin sends to finish an install.
type FinishRequest struct {
	// Handle is the finish handle that the callback sent to home.
	Handle string
	// Bearer is the admin's acting token. Finish uses it to read the
	// members, and to revoke the old statefs key; it never stores it.
	Bearer string
}

// Installed is what Finish answers.
type Installed struct {
	Org Org
	// OldKeyRevoked tells that the organization was connected before, and
	// that the directory revoked the old statefs key.
	OldKeyRevoked bool
}

// Finish finishes an install for who, the admin of the acting token. The
// finish is deleted at once, so a handle works one time, even when Finish
// refuses it. ErrInstallNotYours: the install was started in another
// organization or by another admin. ErrFinishExpired: the handle is
// unknown, used or expired.
//
// Then, in the order of Connect: the members are read with the admin's
// token, and the organization must still have the plugin's member, as a
// service; the code is changed for the bot token; an Enterprise Grid
// install and a workspace of another organization are refused; the
// gateway's new key of slack-gateway is enrolled, and the name the
// directory answers must be a service member; the organization is stored
// with the bot token and no app-level token. When the install is refused
// after Slack gave the token, the token is given back (Revoke), unless it
// is the live token of the workspace's stored record.
//
// After the store, the organization's old inbox rows are deleted, and the
// old statefs key of an organization that installs again is revoked with
// the admin's token, as Reconnect does. Neither undoes the install when it
// fails.
func (i *Installer) Finish(ctx context.Context, who Principal, req FinishRequest) (Installed, error) {
	if req.Handle == "" {
		return Installed{}, ErrFinishExpired
	}
	p, err := i.installs.Take(ctx, StageFinish, StateHash(req.Handle))
	switch {
	case errors.Is(err, ErrNotFound):
		return Installed{}, ErrFinishExpired
	case err != nil:
		return Installed{}, fmt.Errorf("take the finish: %w", err)
	case p.Tenant != who.Tenant || p.Admin == "" || p.Admin != who.Username:
		return Installed{}, ErrInstallNotYours
	case !i.clock.Now().Before(p.ExpiresAt):
		return Installed{}, ErrFinishExpired
	}
	names := BridgeNames(p.TenantSlug)
	if p.Username != "" {
		names = []string{p.Username}
	}
	members, err := i.admins.Members(ctx, req.Bearer)
	if err != nil {
		return Installed{}, fmt.Errorf("read the organization's members: %w", err)
	}
	if bridgeOf(members, names) == "" {
		return Installed{}, fmt.Errorf("%w: the organization has no service member %s; add it (kind service), mint its enrollment URL, and click Add to Slack again",
			ErrBridgeMember, strings.Join(names, " or "))
	}
	code, err := i.sealer.Open(p.Tenant, FieldOAuthCode, p.SealedCode)
	if err != nil {
		return Installed{}, fmt.Errorf("open the code: %w", err)
	}
	grant, err := i.oauth.Exchange(ctx, string(code))
	if err != nil {
		return Installed{}, err
	}
	org, oldIdentity, err := i.store(ctx, p, grant, names, members)
	if err != nil {
		return Installed{}, i.discard(ctx, grant, err)
	}

	// The old rows were for the install before this one: a late
	// app_uninstalled among them must not disconnect this one. A failure
	// here is not fatal: the worker ignores a revocation older than the
	// record.
	_, _ = i.inbox.Clear(ctx, p.Tenant)
	revoked := false
	if i.revoke != nil && oldIdentity != nil {
		revoked = i.revoke.Revoke(ctx, req.Bearer, oldIdentity) == nil
	}
	stored, err := i.orgs.Get(ctx, org.Tenant)
	if err != nil {
		return Installed{}, err
	}
	return Installed{Org: stored, OldKeyRevoked: revoked}, nil
}

// store checks the grant, enrolls the new key and stores the organization.
// It answers the stored record and the identity file of the record it
// replaced (nil when there was none).
func (i *Installer) store(ctx context.Context, p PendingInstall, grant OAuthGrant, names []string, members []Member) (Org, []byte, error) {
	if grant.Enterprise {
		return Org{}, nil, ErrEnterpriseInstall
	}
	taken, err := i.orgs.ByTeam(ctx, grant.TeamID)
	switch {
	case err == nil && taken.Tenant != p.Tenant:
		return Org{}, nil, ErrTeamTaken
	case err != nil && !errors.Is(err, ErrNotFound):
		return Org{}, nil, fmt.Errorf("look up the workspace: %w", err)
	}
	enrollURL, err := i.sealer.Open(p.Tenant, FieldEnrollURL, p.SealedEnrollURL)
	if err != nil {
		return Org{}, nil, fmt.Errorf("open the enrollment URL: %w", err)
	}
	_, identity, err := enrollBridge(ctx, i.enroll, i.newKey, string(enrollURL), names, members)
	if err != nil {
		return Org{}, nil, err
	}
	var oldIdentity []byte
	if old, err := i.orgs.Get(ctx, p.Tenant); err == nil {
		oldIdentity, _ = i.sealer.Open(old.Tenant, FieldIdentity, old.SealedIdentity)
	}
	org := Org{
		Tenant: p.Tenant, TenantSlug: p.TenantSlug,
		TeamID: grant.TeamID, TeamName: grant.TeamName, BotUserID: grant.BotUserID,
		State: OrgConnected, CreatedBy: p.Admin,
	}
	if org.SealedBotToken, err = i.sealer.Seal(org.Tenant, FieldBotToken, []byte(grant.BotToken)); err != nil {
		return Org{}, nil, fmt.Errorf("seal: %w", err)
	}
	if org.SealedIdentity, err = i.sealer.Seal(org.Tenant, FieldIdentity, identity); err != nil {
		return Org{}, nil, fmt.Errorf("seal: %w", err)
	}
	if err := i.orgs.Put(ctx, org); err != nil {
		return Org{}, nil, err
	}
	return org, oldIdentity, nil
}

// discard gives the bot token of a refused install back to Slack, so that
// no live token is left in a workspace that statefs did not connect, and
// answers cause. Slack answers the same bot token to a second install of
// the app in a workspace: when the token is the one of the workspace's
// stored record, it is live, and it stays. When the record cannot be read,
// the token stays too: revoking a live token would end a connection. A
// failure to revoke is added to the error; it never holds the token.
func (i *Installer) discard(ctx context.Context, grant OAuthGrant, cause error) error {
	if grant.BotToken == "" {
		return cause
	}
	if grant.TeamID != "" {
		org, err := i.orgs.ByTeam(ctx, grant.TeamID)
		switch {
		case err != nil && !errors.Is(err, ErrNotFound):
			return cause
		case err == nil:
			live, err := i.sealer.Open(org.Tenant, FieldBotToken, org.SealedBotToken)
			if err != nil || string(live) == grant.BotToken {
				// Unopened (a key missing during a rotation): the token may be
				// the workspace's live one, so it stays (review N2).
				return cause
			}
		}
	}
	if err := i.oauth.Revoke(context.WithoutCancel(ctx), grant.BotToken); err != nil {
		return fmt.Errorf("%w (and the new Slack token could not be revoked: %v)", cause, err)
	}
	return cause
}

// Events takes the events that Slack sends to the gateway (SPEC-0003 §4).
type Events struct {
	orgs  Orgs
	inbox Inbox
	oauth SlackOAuth
	clock Clock

	mu      sync.Mutex
	dropped time.Time // when old rows were last dropped
}

// NewEvents builds Events.
func NewEvents(orgs Orgs, inbox Inbox, oauth SlackOAuth, clock Clock) *Events {
	return &Events{orgs: orgs, inbox: inbox, oauth: oauth, clock: clock}
}

// EventOutcome says what Receive did.
type EventOutcome int

// The outcomes of Receive.
const (
	// EventChallenge: the request was Slack's url_verification; answer
	// Challenge.
	EventChallenge EventOutcome = iota
	// EventStored: the event is in the inbox.
	EventStored
	// EventRepeat: the inbox already holds this event id.
	EventRepeat
	// EventDropped: nothing is to be done with the event (an unknown
	// workspace, an organization that does not use HTTPS events, or a
	// type that has no event).
	EventDropped
)

// EventResult is what Receive answers.
type EventResult struct {
	Outcome   EventOutcome
	Challenge string
}

// Receive is Verify and then Handle. It checks the signature of a
// request, before it reads the body as JSON, and then handles the request: it answers Slack's challenge, or
// stores an event of a connected organization in the inbox. It does no
// other work, so the caller can answer within the 3 seconds Slack allows.
// ErrBadSignature: the request is not Slack's. ErrBadInput: the signed
// body is not an event.
func (e *Events) Receive(ctx context.Context, body []byte, timestamp, signature string) (EventResult, error) {
	if err := e.Verify(body, timestamp, signature); err != nil {
		return EventResult{}, err
	}
	return e.Handle(ctx, body)
}

// Verify checks Slack's signature of a request (SlackOAuth.VerifyEvent).
// It answers ErrBadSignature when the request is not Slack's.
func (e *Events) Verify(body []byte, timestamp, signature string) error {
	return e.oauth.VerifyEvent(body, timestamp, signature, e.clock.Now())
}

// Handle handles a request whose signature Verify has checked: it answers
// Slack's challenge, or stores an event of a connected organization in the
// inbox. ErrBadInput: the body is not an event.
func (e *Events) Handle(ctx context.Context, body []byte) (EventResult, error) {
	now := e.clock.Now()
	var env struct {
		Type      string          `json:"type"`
		Challenge string          `json:"challenge"`
		TeamID    string          `json:"team_id"`
		EventID   string          `json:"event_id"`
		Event     json.RawMessage `json:"event"`
	}
	if json.Unmarshal(body, &env) != nil {
		return EventResult{}, fmt.Errorf("%w: the body is not JSON", ErrBadInput)
	}
	switch env.Type {
	case "url_verification":
		return EventResult{Outcome: EventChallenge, Challenge: env.Challenge}, nil
	case "event_callback":
	default:
		return EventResult{Outcome: EventDropped}, nil
	}
	if env.TeamID == "" || env.EventID == "" || len(env.Event) == 0 {
		return EventResult{}, fmt.Errorf("%w: an event needs team_id, event_id and event", ErrBadInput)
	}
	org, err := e.orgs.ByTeam(ctx, env.TeamID)
	switch {
	case errors.Is(err, ErrNotFound):
		return EventResult{Outcome: EventDropped}, nil // not a workspace of ours: Slack must not retry
	case err != nil:
		return EventResult{}, fmt.Errorf("look up the workspace: %w", err)
	case !org.HTTPEvents() || (org.State != OrgConnected && org.State != OrgPaused):
		return EventResult{Outcome: EventDropped}, nil
	}
	e.dropOld(ctx, now)
	added, err := e.inbox.Add(ctx, InboxEvent{EventID: env.EventID, Tenant: org.Tenant, Team: env.TeamID, Payload: body, ReceivedAt: now})
	switch {
	case err != nil:
		return EventResult{}, fmt.Errorf("store the event: %w", err)
	case !added:
		return EventResult{Outcome: EventRepeat}, nil
	}
	return EventResult{Outcome: EventStored}, nil
}

// dropOld deletes the rows older than InboxTTL, at most once a minute on
// this replica, so the inbox of an organization whose worker is not
// running does not grow.
func (e *Events) dropOld(ctx context.Context, now time.Time) {
	e.mu.Lock()
	due := now.Sub(e.dropped) >= time.Minute
	if due {
		e.dropped = now
	}
	e.mu.Unlock()
	if due {
		_, _ = e.inbox.Drop(ctx, now.Add(-InboxTTL))
	}
}
