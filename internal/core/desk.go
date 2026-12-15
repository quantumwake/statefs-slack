package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// PeopleDesk is what a person does to connect their Slack user to statefs,
// and what an admin does with the connected people and the Talk settings
// (SPEC-0005 §3.1, §7).
type PeopleDesk struct {
	orgs    Orgs
	people  People
	sealer  Sealer
	slack   SlackPeople
	member  MemberCheck
	replier Replier
	clock   Clock
	link    func(code, org string) string
	random  func([]byte) error
	forms   AskForms // nil: no /statefs ask
	noter   Noter    // nil: no note after a change of rights
	inbox   Inbox
	socket  bool // it serves the workspaces that have their own Slack app

	mu     sync.Mutex
	cached map[string]*userList // tenant and workspace → its people
}

// userList is the people of one workspace, read at most once every
// usersTTL. Its lock lets one request read while the others wait.
type userList struct {
	mu    sync.Mutex
	at    time.Time
	users []SlackUser
}

const (
	// connectTTL is how long a connect link works.
	connectTTL = 10 * time.Minute
	// usersTTL is how long the people of a workspace are kept: Slack limits
	// users.list.
	usersTTL = 10 * time.Minute
	// maxUserLists bounds the workspaces whose people are kept.
	maxUserLists = 200
	// maxFound is the most people that one search answers.
	maxFound = 20
	// maxSelected bounds the selected people of a link.
	maxSelected = 200
)

// NewPeopleDesk builds a PeopleDesk. link makes the address of home's
// connect page for a code and the slug of its organization.
func NewPeopleDesk(orgs Orgs, people People, sealer Sealer, slack SlackPeople, member MemberCheck, replier Replier, link func(code, org string) string, clock Clock) *PeopleDesk {
	return &PeopleDesk{
		orgs: orgs, people: people, sealer: sealer, slack: slack, member: member, replier: replier, link: link, clock: clock,
		random: func(b []byte) error { _, err := rand.Read(b); return err },
		cached: map[string]*userList{},
	}
}

// WithRandom replaces the source of the codes (a test).
func (d *PeopleDesk) WithRandom(f func([]byte) error) *PeopleDesk {
	d.random = f
	return d
}

// WithAsk turns on /statefs ask: forms opens the form, and inbox takes
// what a person sends with it to the worker.
func (d *PeopleDesk) WithAsk(forms AskForms, inbox Inbox) *PeopleDesk {
	d.forms, d.inbox = forms, inbox
	return d
}

// WithOwnApps makes the desk serve the workspaces that have their own Slack
// app: the worker gets their commands, forms and clicks over Socket Mode. A
// desk without it serves the workspaces of the statefs Slack app, whose
// commands, forms and clicks come over HTTPS. Each desk refuses the
// questions and clicks of the other's workspaces, so one app cannot act for
// a workspace that another app connects to statefs.
func (d *PeopleDesk) WithOwnApps() *PeopleDesk {
	d.socket = true
	return d
}

// otherApp tells if the workspace is connected with another Slack app than
// the one that this desk serves.
func (d *PeopleDesk) otherApp(org Org) bool { return org.HTTPEvents() == d.socket }

// WithNotes turns on the note in the Slack channel after a save that
// changes who has a permission (SPEC-0007 D3). The API process posts it:
// it serves the save, and it can open the bot token. A note that fails
// never fails the save.
func (d *PeopleDesk) WithNotes(n Noter) *PeopleDesk {
	d.noter = n
	return d
}

// SlackCommand is a /statefs command, as Slack sent it. It is made only
// after its signature is checked, or from the organization's own Socket Mode
// connection.
type SlackCommand struct {
	Team, Channel, User, Text string
	// ReplyURL is Slack's response address, and Trigger what opens a form.
	ReplyURL, Trigger string
}

const commandHelp = "Commands:\n• `/statefs ask`: pick an agent from a list, and ask it something.\n• `/statefs agents`: see the agents in this channel.\n• `/statefs connect`: connect your Slack user to your statefs account, so that you can talk to agents.\n• `/statefs disconnect`: end the connection.\n\nYou can also reply in the thread of an agent, or start a message with its name: `@coder-two …`. Slack does not complete the names of agents."

// Command does a /statefs command and answers the private text for the
// person who typed it. The answer "" says nothing: a form opened.
func (d *PeopleDesk) Command(ctx context.Context, c SlackCommand) (string, error) {
	if CleanID(c.User) == "" || CleanID(c.User) != c.User || c.Team == "" {
		return "", fmt.Errorf("%w: a command needs team_id and user_id", ErrBadInput)
	}
	word := ""
	if f := strings.Fields(c.Text); len(f) > 0 {
		word = strings.ToLower(f[0])
	}
	switch word {
	case "connect", "disconnect":
	case "ask", "agents":
		if d.forms == nil {
			return commandHelp, nil
		}
	default:
		return commandHelp, nil
	}
	org, err := d.orgs.ByTeam(ctx, c.Team)
	if errors.Is(err, ErrNotFound) || (err == nil && org.State != OrgConnected && org.State != OrgPaused) {
		return "This Slack workspace is not connected to a statefs organization. An admin can connect it in statefs, under Plugins → Slack.", nil
	}
	if err != nil {
		return "", fmt.Errorf("look up the workspace: %w", err)
	}

	if word == "ask" || word == "agents" {
		return d.agentCommand(ctx, org, c, word)
	}
	if word == "disconnect" {
		p, err := d.people.Person(ctx, org.Tenant, org.TeamID, c.User)
		if errors.Is(err, ErrNotFound) {
			return "Your Slack user is not connected to a statefs account.", nil
		}
		if err != nil {
			return "", err
		}
		if err := d.people.DeletePerson(ctx, org.Tenant, org.TeamID, c.User, ""); err != nil {
			return "", err
		}
		return "Your Slack user is not connected to the statefs account *" + EscapeSlack(p.Member) + "* any more.", nil
	}

	raw := make([]byte, 32)
	if err := d.random(raw); err != nil {
		return "", fmt.Errorf("make a code: %w", err)
	}
	code := base64.RawURLEncoding.EncodeToString(raw)
	now := d.clock.Now()
	wait := ConnectCode{CodeHash: StateHash(code), Tenant: org.Tenant, Team: org.TeamID, SlackUser: c.User, ExpiresAt: now.Add(connectTTL)}
	if c.ReplyURL != "" {
		if wait.SealedReply, err = d.sealer.Seal(org.Tenant, FieldReplyURL, []byte(c.ReplyURL)); err != nil {
			return "", fmt.Errorf("seal: %w", err)
		}
	}
	_, _ = d.people.PruneCodes(ctx, now)
	if err := d.people.SaveCode(ctx, wait); err != nil {
		return "", err
	}
	return "<" + d.link(code, org.TenantSlug) + "|Connect your statefs account>. The link works one time, for 10 minutes. *Do not give it to another person:* it connects them to your Slack user.", nil
}

// mayTalk answers the conversation of the link of a channel when the
// person may talk to agents there, or why they may not. The worker checks
// this again, with the list of members, before a question goes anywhere.
func (d *PeopleDesk) mayTalk(ctx context.Context, org Org, channel, user string) (conversation, why string, err error) {
	if org.State != OrgConnected {
		return "", "Slack is paused for " + EscapeSlack(org.TenantSlug) + ", so nobody can talk to agents now. An admin must sign in to statefs.", nil
	}
	links, err := d.orgs.Links(ctx, org.Tenant)
	if err != nil {
		return "", "", fmt.Errorf("read the links: %w", err)
	}
	i := slices.IndexFunc(links, func(l LinkRecord) bool { return l.Channel == channel })
	if i < 0 {
		return "", "This Slack channel is not linked to a statefs channel. Go to a linked channel, or ask an admin to add a link in statefs, under Plugins → Slack.", nil
	}
	conversation = links[i].Conversation
	p, err := d.people.Person(ctx, org.Tenant, org.TeamID, user)
	if errors.Is(err, ErrNotFound) {
		return "", "First connect your statefs account: type `/statefs connect`.", nil
	}
	if err != nil {
		return "", "", err
	}
	rights, err := RightsOf(ctx, d.people, org.Tenant, conversation, p)
	if err != nil {
		return "", "", err
	}
	if !rights.Gives(PermTalk) {
		return "", "You cannot talk to agents in this channel. Ask an admin of " + EscapeSlack(org.TenantSlug) + ".", nil
	}
	return conversation, "", nil
}

// otherAppText answers a question that came from another Slack app than the
// one that connects the workspace to statefs. A form opens only for the app
// whose command asked for it, and the bot token is of the connected app.
const otherAppText = "This command is of another Slack app than the one that connects this workspace to statefs. Use the /statefs command of the connected app."

// agentCommand does /statefs agents and /statefs ask [agent] [text].
func (d *PeopleDesk) agentCommand(ctx context.Context, org Org, c SlackCommand, word string) (string, error) {
	conversation, why, err := d.mayTalk(ctx, org, c.Channel, c.User)
	if err != nil || why != "" {
		return why, err
	}
	agents, err := d.people.AgentsOf(ctx, org.Tenant, conversation)
	if err != nil {
		return "", err
	}
	now := d.clock.Now()
	agents = slices.DeleteFunc(agents, func(a Agent) bool { return now.Sub(a.LastActive) > agentWindow })
	if len(agents) == 0 {
		return "No agent posted in this channel in the last 24 hours.", nil
	}
	if word == "agents" {
		var b strings.Builder
		b.WriteString("Agents in this channel:")
		for _, a := range agents {
			b.WriteString("\n• " + AgentLabel(agents, a) + ", active " + Ago(now.Sub(a.LastActive)))
		}
		b.WriteString("\n\nTo ask one of them something, type `/statefs ask`.")
		return b.String(), nil
	}

	if d.otherApp(org) {
		return otherAppText, nil
	}
	f := AskForm{Channel: c.Channel, Agents: agents, Now: now}
	_, f.Text, _ = strings.Cut(strings.TrimSpace(c.Text), " ")
	f.Text = strings.TrimSpace(f.Text)
	// A first word that is the name of one agent picks it.
	name, rest, _ := strings.Cut(f.Text, " ")
	if to, _ := pick(agents, strings.TrimPrefix(name, "@")); to != "" {
		f.Session, f.Text = to, strings.TrimSpace(rest)
	}
	f.Text = firstRunes(f.Text, MaxAskText)
	bot, err := d.botToken(org)
	if err != nil {
		return "", err
	}
	if err := d.forms.OpenAsk(ctx, bot, c.Trigger, f); err != nil {
		return "", fmt.Errorf("open the form: %w", err)
	}
	return "", nil
}

// AgentLabel is the name of an agent in a list: its handle, and its short
// session id too when another agent of the list has the same handle.
func AgentLabel(all []Agent, a Agent) string {
	for _, o := range all {
		if o.Handle == a.Handle && o.Session != a.Session {
			return a.Handle + " #" + shortSession(a.Session)
		}
	}
	return a.Handle
}

// Ago says how long ago something was, in words.
func Ago(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return "now"
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d/time.Minute))
	}
	return fmt.Sprintf("%d hours ago", int(d/time.Hour))
}

// firstRunes cuts s to at most n characters.
func firstRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// The fields of the form that SendAsk can refuse.
const (
	AskFieldAgent = "agent"
	AskFieldText  = "text"
)

// SendAsk takes what Slack sends when a person does something with a form,
// and gives a sent question to the worker. A field and why say what is
// wrong with it: the form stays open with that text. Slack signed the
// request, or sent it on the organization's own connection, so the person, the channel and the workspace are what Slack says.
// Anything but a sent question is ignored.
func (d *PeopleDesk) SendAsk(ctx context.Context, payload []byte) (field, why string, err error) {
	if d.forms == nil {
		return "", "", nil
	}
	a, ok := d.forms.ReadAsk(payload)
	if !ok {
		return "", "", nil
	}
	if a.ID == "" || a.Team == "" || a.Channel == "" || CleanID(a.User) == "" || CleanID(a.User) != a.User {
		return "", "", fmt.Errorf("%w: this is not the form of /statefs ask", ErrBadInput)
	}
	switch a.Text = strings.TrimSpace(a.Text); {
	case !IsSessionID(a.Session):
		return AskFieldAgent, "Pick an agent.", nil
	case a.Text == "":
		return AskFieldText, "Write your question.", nil
	}
	a.Text = firstRunes(a.Text, MaxAskText)
	org, err := d.orgs.ByTeam(ctx, a.Team)
	if errors.Is(err, ErrNotFound) {
		return AskFieldText, "This Slack workspace is not connected to a statefs organization any more.", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("look up the workspace: %w", err)
	}
	if d.otherApp(org) {
		return AskFieldText, otherAppText, nil
	}
	if _, why, err := d.mayTalk(ctx, org, a.Channel, a.User); err != nil || why != "" {
		return AskFieldText, strings.ReplaceAll(why, "`", ""), err
	}
	a.At = d.clock.Now()
	row, err := askEvent(org.Tenant, a)
	if err != nil {
		return "", "", err
	}
	if _, err := d.inbox.Add(ctx, row); err != nil {
		return "", "", err
	}
	return "", "", nil
}

// Click takes a click on Approve or Refuse, and gives it to the worker,
// which decides if it counts. handled is false when the payload is not such
// a click.
func (d *PeopleDesk) Click(ctx context.Context, payload []byte) (handled bool, err error) {
	if d.forms == nil {
		return false, nil
	}
	c, ok := d.forms.ReadDecision(payload)
	if !ok {
		return false, nil
	}
	if c.ID == "" || c.Team == "" || c.Channel == "" || c.TS == "" || !IsULID(c.Question) || CleanID(c.User) == "" || CleanID(c.User) != c.User {
		return true, fmt.Errorf("%w: this is not a button of statefs", ErrBadInput)
	}
	org, err := d.orgs.ByTeam(ctx, c.Team)
	if err != nil {
		return true, fmt.Errorf("look up the workspace: %w", err)
	}
	if d.otherApp(org) {
		return true, fmt.Errorf("%w: another Slack app connects this workspace to statefs, so a button of this one does nothing", ErrBadInput)
	}
	c.At = d.clock.Now()
	row, err := decisionEvent(org.Tenant, c)
	if err != nil {
		return true, err
	}
	_, err = d.inbox.Add(ctx, row)
	return true, err
}

// ConnectPreview is what home shows before the person clicks Connect.
// Every value comes from the gateway, not from the link.
type ConnectPreview struct {
	SlackUser SlackUser
	TeamID    string
	TeamName  string
	Org       string // the organization's slug
	Member    string // the statefs member of the token
	ExpiresAt time.Time
}

// waiting checks a code and the token of the person who opened the link:
// the code is waiting, and the account is a person of the organization that
// owns the workspace.
func (d *PeopleDesk) waiting(ctx context.Context, bearer, code string) (ConnectCode, Org, Principal, error) {
	fail := func(err error) (ConnectCode, Org, Principal, error) { return ConnectCode{}, Org{}, Principal{}, err }
	who, err := d.member.Person(ctx, bearer)
	if err != nil {
		return fail(err)
	}
	if !WellFormedToken(code) {
		return fail(ErrCodeExpired)
	}
	wait, err := d.people.Code(ctx, StateHash(code))
	switch {
	case errors.Is(err, ErrNotFound):
		return fail(ErrCodeExpired)
	case err != nil:
		return fail(err)
	case !d.clock.Now().Before(wait.ExpiresAt):
		return fail(ErrCodeExpired)
	case who.Tenant != wait.Tenant:
		return fail(ErrWrongOrg)
	}
	org, err := d.orgs.Get(ctx, wait.Tenant)
	switch {
	case errors.Is(err, ErrNotFound):
		return fail(ErrCodeExpired)
	case err != nil:
		return fail(err)
	case org.TeamID != wait.Team || (org.State != OrgConnected && org.State != OrgPaused):
		return fail(ErrCodeExpired) // the organization has another workspace now, or none
	}
	return wait, org, who, nil
}

// botToken opens the bot token of an organization for one call.
func (d *PeopleDesk) botToken(org Org) (string, error) {
	bot, err := d.sealer.Open(org.Tenant, FieldBotToken, org.SealedBotToken)
	if err != nil {
		return "", fmt.Errorf("open the bot token: %w", err)
	}
	return string(bot), nil
}

// slackUser answers a Slack user who may be connected: a person of the
// workspace.
func (d *PeopleDesk) slackUser(ctx context.Context, org Org, id string) (SlackUser, error) {
	bot, err := d.botToken(org)
	if err != nil {
		return SlackUser{}, err
	}
	u, err := d.slack.User(ctx, bot, org.TeamID, id)
	if errors.Is(err, ErrNotFound) || (err == nil && u.Outside) {
		return SlackUser{}, fmt.Errorf("%w: this Slack user is not a person of the workspace", ErrBadInput)
	}
	return u, err
}

// Preview answers what a connect link connects. It uses nothing up.
func (d *PeopleDesk) Preview(ctx context.Context, bearer, code string) (ConnectPreview, error) {
	wait, org, who, err := d.waiting(ctx, bearer, code)
	if err != nil {
		return ConnectPreview{}, err
	}
	u, err := d.slackUser(ctx, org, wait.SlackUser)
	if err != nil {
		return ConnectPreview{}, err
	}
	return ConnectPreview{SlackUser: u, TeamID: org.TeamID, TeamName: org.TeamName, Org: org.TenantSlug, Member: who.Username, ExpiresAt: wait.ExpiresAt}, nil
}

// Confirm connects the Slack user of a code to the person of the token. It
// uses the code up before it stores the connection, and tells the Slack
// side afterwards.
func (d *PeopleDesk) Confirm(ctx context.Context, bearer, code string) (Person, error) {
	wait, org, who, err := d.waiting(ctx, bearer, code)
	if err != nil {
		return Person{}, err
	}
	if _, err := d.slackUser(ctx, org, wait.SlackUser); err != nil {
		return Person{}, err
	}
	if _, err := d.people.TakeCode(ctx, wait.CodeHash); errors.Is(err, ErrNotFound) {
		return Person{}, ErrCodeExpired
	} else if err != nil {
		return Person{}, err
	}
	p := Person{Tenant: org.Tenant, Team: org.TeamID, SlackUser: wait.SlackUser, Member: who.Username, ConnectedAt: d.clock.Now()}
	if err := d.people.PutPerson(ctx, p); err != nil {
		return Person{}, err
	}
	if len(wait.SealedReply) > 0 && d.replier != nil {
		if to, err := d.sealer.Open(org.Tenant, FieldReplyURL, wait.SealedReply); err == nil {
			// A courtesy: the connection stands, whatever Slack answers.
			_ = d.replier.Reply(ctx, string(to), "Your Slack user is now connected to the statefs account *"+EscapeSlack(p.Member)+"* of "+EscapeSlack(org.TenantSlug)+". If this is not your account, type `/statefs disconnect`.")
		}
	}
	return p, nil
}

// org answers the record of an admin's organization that is joined to
// Slack.
func (d *PeopleDesk) org(ctx context.Context, tenant string) (Org, error) {
	org, err := d.orgs.Get(ctx, tenant)
	switch {
	case errors.Is(err, ErrNotFound):
		return Org{}, ErrNotConnected
	case err != nil:
		return Org{}, err
	case org.State != OrgConnected && org.State != OrgPaused:
		return Org{}, ErrNotConnected
	}
	return org, nil
}

// ConnectedPerson is a connection as an admin's page shows it.
type ConnectedPerson struct {
	Person
	// Name is the name in Slack, "" when the user is gone or Slack does not
	// answer.
	Name, Picture string
}

// List answers the connected people of the admin's organization.
func (d *PeopleDesk) List(ctx context.Context, who Principal) ([]ConnectedPerson, error) {
	org, err := d.org(ctx, who.Tenant)
	if err != nil {
		return nil, err
	}
	people, err := d.people.PeopleOf(ctx, org.Tenant, org.TeamID)
	if err != nil || len(people) == 0 {
		return nil, err
	}
	names := d.names(ctx, org)
	out := make([]ConnectedPerson, len(people))
	for i, p := range people {
		out[i] = ConnectedPerson{Person: p, Name: names[p.SlackUser].Name, Picture: names[p.SlackUser].Picture}
	}
	return out, nil
}

// names answers the people of the workspace by id. Names are a help for
// the admin: when Slack does not answer, the ids still show.
func (d *PeopleDesk) names(ctx context.Context, org Org) map[string]SlackUser {
	by := map[string]SlackUser{}
	users, _ := d.users(ctx, org)
	for _, u := range users {
		by[u.ID] = u
	}
	return by
}

// Remove ends the connection of a Slack user.
func (d *PeopleDesk) Remove(ctx context.Context, who Principal, slackUser string) error {
	org, err := d.org(ctx, who.Tenant)
	if err != nil {
		return err
	}
	return d.people.DeletePerson(ctx, org.Tenant, org.TeamID, slackUser, "")
}

// FoundUser is a person of a search, with the member they are connected to
// ("" for none).
type FoundUser struct {
	SlackUser
	Member string
}

// Search answers the people of the workspace whose name holds q, or whose
// id is q, ordered by name, at most 20.
func (d *PeopleDesk) Search(ctx context.Context, who Principal, q string) ([]FoundUser, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" || len(q) > 100 {
		return nil, fmt.Errorf("%w: q is a part of a name", ErrBadInput)
	}
	org, err := d.org(ctx, who.Tenant)
	if err != nil {
		return nil, err
	}
	users, err := d.users(ctx, org)
	if err != nil {
		return nil, err
	}
	var out []FoundUser
	for _, u := range users {
		if strings.ToLower(u.ID) == q || strings.Contains(strings.ToLower(u.Name), q) || strings.Contains(strings.ToLower(u.RealName), q) {
			out = append(out, FoundUser{SlackUser: u})
		}
	}
	slices.SortFunc(out, func(x, y FoundUser) int {
		if c := strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)); c != 0 {
			return c
		}
		return strings.Compare(x.ID, y.ID)
	})
	if len(out) > maxFound {
		out = out[:maxFound]
	}
	return d.withMembers(ctx, org, out)
}

// withMembers fills in who each user is connected to.
func (d *PeopleDesk) withMembers(ctx context.Context, org Org, users []FoundUser) ([]FoundUser, error) {
	people, err := d.people.PeopleOf(ctx, org.Tenant, org.TeamID)
	if err != nil {
		return nil, err
	}
	by := map[string]string{}
	for _, p := range people {
		by[p.SlackUser] = p.Member
	}
	for i := range users {
		users[i].Member = by[users[i].ID]
	}
	return users, nil
}

// users answers the people of an organization's workspace, from memory when
// they were read in the last 10 minutes.
func (d *PeopleDesk) users(ctx context.Context, org Org) ([]SlackUser, error) {
	key := org.Tenant + "\x00" + org.TeamID
	d.mu.Lock()
	l := d.cached[key]
	if l == nil {
		if len(d.cached) >= maxUserLists {
			clear(d.cached)
		}
		l = &userList{}
		d.cached[key] = l
	}
	d.mu.Unlock()

	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.at.IsZero() && d.clock.Now().Sub(l.at) < usersTTL {
		return l.users, nil
	}
	bot, err := d.botToken(org)
	if err != nil {
		return nil, err
	}
	users, err := d.slack.Users(ctx, bot, org.TeamID)
	if err != nil {
		return nil, err
	}
	l.users, l.at = users, d.clock.Now()
	return users, nil
}

// SelectedUser is a selected person as an admin's page shows them.
type SelectedUser struct {
	TalkPerson
	// Name is the name in Slack ("" when the user is gone), and Connected
	// the member that the Slack user is connected to now ("" for none). The
	// selection works only while Connected is Member.
	Name, Picture, Connected string
}

// TalkView is the setting of a permission as an admin's page shows it.
type TalkView struct {
	TalkSettings
	Selected []SelectedUser
}

// linkPerms are the permissions of a link, in the order that pages show.
var linkPerms = slices.Concat([]string{PermTalk, PermApprove, PermInstruct}, SubPerms)

// Permissions answers the settings of a link, by permission. ErrNotFound:
// there is no such link.
func (d *PeopleDesk) Permissions(ctx context.Context, who Principal, conversation string) (map[string]TalkView, error) {
	org, err := d.org(ctx, who.Tenant)
	if err != nil {
		return nil, err
	}
	out, selected := map[string]TalkView{}, 0
	for _, perm := range linkPerms {
		s, err := d.people.Permission(ctx, org.Tenant, conversation, perm)
		if err != nil {
			return nil, err
		}
		out[perm] = TalkView{TalkSettings: s}
		selected += len(s.People)
	}
	if selected == 0 {
		return out, nil
	}
	people, err := d.people.PeopleOf(ctx, org.Tenant, org.TeamID)
	if err != nil {
		return nil, err
	}
	now := map[string]string{}
	for _, p := range people {
		now[p.SlackUser] = p.Member
	}
	names := d.names(ctx, org)
	for perm, view := range out {
		for _, t := range view.People {
			u := names[t.SlackUser]
			view.Selected = append(view.Selected, SelectedUser{TalkPerson: t, Name: u.Name, Picture: u.Picture, Connected: now[t.SlackUser]})
		}
		out[perm] = view
	}
	return out, nil
}

// PermissionChange is what an admin saves for one permission. People are
// the selected Slack users with the member that the admin's page showed for
// each.
type PermissionChange struct {
	Mode   string
	People []TalkPerson
}

// check tells what is wrong with a change on its own.
func (c PermissionChange) check() error {
	if c.Mode != TalkNobody && c.Mode != TalkAll && c.Mode != TalkSelected {
		return fmt.Errorf("%w: mode is nobody, all or selected", ErrBadInput)
	}
	if c.Mode != TalkSelected && len(c.People) > 0 {
		return fmt.Errorf("%w: people goes with the mode selected only", ErrBadInput)
	}
	if len(c.People) > maxSelected {
		return fmt.Errorf("%w: at most %d people can be selected; use the mode all", ErrBadInput, maxSelected)
	}
	seen := map[string]bool{}
	for _, p := range c.People {
		if CleanID(p.SlackUser) == "" || CleanID(p.SlackUser) != p.SlackUser || len(p.SlackUser) > 32 || seen[p.SlackUser] {
			return fmt.Errorf("%w: people are Slack user ids, each one time", ErrBadInput)
		}
		seen[p.SlackUser] = true
	}
	return nil
}

// SetPermissions changes permissions of a link, all or none of them. A
// permission that changes does not name stays as it is.
func (d *PeopleDesk) SetPermissions(ctx context.Context, who Principal, conversation string, changes map[string]PermissionChange) error {
	for perm, c := range changes {
		if !IsPermission(perm) {
			return fmt.Errorf("%w: there is no permission %q", ErrBadInput, perm)
		}
		if err := c.check(); err != nil {
			return err
		}
	}
	if len(changes) == 0 {
		return fmt.Errorf("%w: no permission to set", ErrBadInput)
	}
	org, err := d.org(ctx, who.Tenant)
	if err != nil {
		return err
	}
	next := map[string]TalkSettings{}
	before := map[string]TalkSettings{}
	for perm, c := range changes {
		if err := d.known(ctx, org, conversation, perm, c.People); err != nil {
			return err
		}
		if d.noter != nil {
			if before[perm], err = d.people.Permission(ctx, org.Tenant, conversation, perm); err != nil {
				return err
			}
		}
		next[perm] = TalkSettings{Mode: c.Mode, People: c.People, ChangedBy: who.Username, ChangedAt: d.clock.Now()}
	}
	if err := d.people.SetPermissions(ctx, org.Tenant, org.TeamID, conversation, next); err != nil {
		return err
	}
	d.note(ctx, org, who, conversation, before)
	return nil
}

// known checks that each selected person is selected already or is a person
// of the workspace.
func (d *PeopleDesk) known(ctx context.Context, org Org, conversation, perm string, people []TalkPerson) error {
	if len(people) == 0 {
		return nil
	}
	old, err := d.people.Permission(ctx, org.Tenant, conversation, perm)
	if err != nil {
		return err
	}
	users, err := d.users(ctx, org)
	if err != nil {
		return err
	}
	for _, p := range people {
		kept := slices.ContainsFunc(old.People, func(o TalkPerson) bool { return o.SlackUser == p.SlackUser })
		if !kept && !slices.ContainsFunc(users, func(u SlackUser) bool { return u.ID == p.SlackUser }) {
			return fmt.Errorf("%w: %s is not a person of the workspace", ErrBadInput, p.SlackUser)
		}
	}
	return nil
}

// permLabels are the names of the permissions in a note, in the order of
// linkPerms.
var permLabels = map[string]string{PermTalk: "Talk", PermApprove: "Approve", PermInstruct: "Instruct", PermMerge: "Merge", PermRelease: "Release", PermDelete: "Delete"}

// maxNoted is the most names that a note lists.
const maxNoted = 10

// note tells the Slack channel of a link that a save changed who has a
// permission: one note for each save, none when nothing changed. A failure
// is dropped on purpose: the save was done, and the note is only a courtesy.
// The note holds the name of the admin, the labels of the permissions and
// the names of the people, each escaped, and nothing else. It mentions
// nobody.
func (d *PeopleDesk) note(ctx context.Context, org Org, who Principal, conversation string, before map[string]TalkSettings) {
	if d.noter == nil {
		return
	}
	var parts []string
	var names map[string]SlackUser
	for _, perm := range linkPerms {
		old, ok := before[perm]
		if !ok {
			continue // not in this save
		}
		// What is stored now is the merged result, not the request: a
		// selection that stopped stays as it was unless the admin gave it
		// again.
		s, err := d.people.Permission(ctx, org.Tenant, conversation, perm)
		if err != nil || !changedWho(old, s) {
			continue
		}
		if names == nil {
			names = d.names(ctx, org)
		}
		parts = append(parts, permLabels[perm]+" is now for "+whoText(s, names)+".")
	}
	if len(parts) == 0 {
		return
	}
	links, err := d.orgs.Links(ctx, org.Tenant)
	if err != nil {
		return
	}
	i := slices.IndexFunc(links, func(l LinkRecord) bool { return l.Conversation == conversation })
	if i < 0 {
		return
	}
	bot, err := d.botToken(org)
	if err != nil {
		return
	}
	text := "Permissions changed by " + plainName(who.Username) + ": " + strings.Join(parts, " ")
	_ = d.noter.Note(ctx, bot, links[i].Channel, text)
}

// changedWho tells if the setting names other people than before: another
// mode, or another set of selected pairs of a Slack user and a member. A
// person who is selected again through another member is a change.
func changedWho(old, now TalkSettings) bool {
	if old.Mode == "" {
		old.Mode = TalkNobody
	}
	if old.Mode != now.Mode {
		return true
	}
	if now.Mode != TalkSelected {
		return false
	}
	ids := func(s TalkSettings) []string {
		out := make([]string, len(s.People))
		for i, p := range s.People {
			out[i] = p.SlackUser + "\x00" + p.Member
		}
		slices.Sort(out)
		return out
	}
	return !slices.Equal(ids(old), ids(now))
}

// whoText says who a setting names, in words that are safe in a note.
func whoText(s TalkSettings, names map[string]SlackUser) string {
	switch {
	case s.Mode == TalkAll:
		return "all connected members"
	case s.Mode != TalkSelected || len(s.People) == 0:
		return "nobody"
	}
	var list []string
	for _, p := range s.People {
		name := names[p.SlackUser].Name
		if name == "" {
			name = p.SlackUser
		}
		list = append(list, plainName(name))
	}
	slices.Sort(list)
	if len(list) > maxNoted {
		list = append(list[:maxNoted], fmt.Sprintf("and %d more", len(list)-maxNoted))
	}
	return strings.Join(list, ", ")
}

// plainName makes a name safe for a note: no markup, no line break, no
// control character, and at most 40 characters.
func plainName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = EscapeSlack(firstRunes(strings.TrimSpace(s), 40))
	return strings.NewReplacer("*", "", "_", "", "~", "", "`", "").Replace(s)
}
