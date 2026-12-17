package gatewayhttp

import (
	_ "embed"
	"net/url"
	"regexp"
	"slices"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// manifest is the Slack app manifest (deploy/slack-app-manifest.yaml; a
// test keeps the two equal).
//
//go:embed manifest.yaml
var manifest string

// comments are the comments of the manifest. The link that creates the app
// leaves them out: they are half of it, and a browser or Slack may refuse a
// long address.
var comments = regexp.MustCompile(`(?m)^[ \t]*#.*\n|[ \t]+#.*$`)

// Plugin describes the Slack plugin to a page that renders plugins from a
// description (GET /v1/plugin). It holds no secret and nothing of any
// organization: it is the same for everyone.
type Plugin struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Version     int    `json:"version"`
	// Install is Add to Slack: a call whose answer holds an address that
	// the page opens (Redirect names the field). The handler leaves it out
	// when the statefs Slack app is not configured.
	Install *InstallAction `json:"install,omitempty"`
	// Advanced is the way of SPEC-0002: the admin makes a Slack app of
	// their own and pastes two tokens.
	Advanced    Advanced        `json:"advanced"`
	Member      Member          `json:"member"`
	Reconnect   Action          `json:"reconnect"`
	Disconnect  Action          `json:"disconnect"`
	State       Action          `json:"state"`
	Choices     []Action        `json:"choices"`
	LinkActions map[string]Link `json:"link_actions"`
	// OutKinds are the kinds of posts that a link can select in its "kinds",
	// and OutKindsDefault the ones of a link with an empty list. A question
	// kind (post.ask_...) is not in them: it follows post.question. A page
	// offers only these kinds, because the gateway refuses a list with a
	// kind that it does not know. The default is the one of the worker, which
	// has no option for it; with an option, this field must follow it.
	OutKinds        []string `json:"out_kinds"`
	OutKindsDefault []string `json:"out_kinds_default"`
	// People and LinkPermissions are "talk to agents" (docs/SPEC-0005,
	// docs/api-talk-to-agents.md): the people who connected their account,
	// and who may do what through a link. The handler leaves them out when
	// they are off.
	People          *PeopleActions   `json:"people,omitempty"`
	LinkPermissions *LinkPermissions `json:"link_permissions,omitempty"`
	// States are the words of the "state" field of GET /v1/slack, by
	// state; Reasons are the words of a "reason" (of the org or of a link),
	// by reason; Errors are the words of each error code of the API. A
	// page fills {sponsor} from the "sponsor" field of GET /v1/slack and
	// {channel_name} from the link's channel_name.
	States  map[string]StateWord `json:"states"`
	Reasons map[string]string    `json:"reasons"`
	Errors  map[string]string    `json:"errors"`
}

// PeopleActions are the calls for the connected people. Connect is for any
// person of the organization, with their own token; the rest is for admins.
type PeopleActions struct {
	Connect struct {
		Lookup  Call `json:"lookup"`
		Confirm Call `json:"confirm"`
	} `json:"connect"`
	List   Call `json:"list"`
	Remove Call `json:"remove"`
	Search Call `json:"search"`
}

// LinkPermissions are the calls for the permissions of a link, and the
// permissions that there are.
type LinkPermissions struct {
	Get Call `json:"get"`
	Set Call `json:"set"`
	// Search finds people in the Slack channel of the link. A page that does
	// not know it uses PeopleActions.Search, which looks in the channels of
	// all links.
	Search Call         `json:"search"`
	Items  []Permission `json:"items"`
}

// Permission is one permission of a link.
type Permission struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Help  string `json:"help"`
	// Includes names the permissions that this one gives too (SPEC-0007 §1).
	// home draws them; the gateway enforces them.
	Includes []string `json:"includes,omitempty"`
	// Parent names the permission that this one needs: it counts only for a
	// person who has the parent too (SPEC-0007 §1).
	Parent string `json:"parent,omitempty"`
	// Kinds are the kinds of posts that this permission needs on a statefs
	// channel with kind rules (SPEC-0008 §5). The gateway does not check
	// them: statefs does, when the post is written.
	Kinds []string `json:"kinds"`
}

// Call is one call of the API with no words of its own.
type Call struct {
	Method string   `json:"method"`
	Path   string   `json:"path"`
	Body   []string `json:"body,omitempty"`
}

func peopleActions() *PeopleActions {
	p := &PeopleActions{
		List:   Call{Method: "GET", Path: "/v1/slack/people"},
		Remove: Call{Method: "DELETE", Path: "/v1/slack/people/{slack_user}"},
		Search: Call{Method: "GET", Path: "/v1/slack/users?q={q}"},
	}
	p.Connect.Lookup = Call{Method: "POST", Path: "/v1/slack/people/lookup", Body: []string{"code"}}
	p.Connect.Confirm = Call{Method: "POST", Path: "/v1/slack/people", Body: []string{"code"}}
	return p
}

// InstallAction is the call of Add to Slack: a POST of Body, whose JSON
// answer holds the address to open in the field named by Redirect. Slack
// sends the admin back to home with ?plugin=slack&finish=<handle>; home
// then calls Finish with the admin's token and the value of the query
// parameter Finish.Param, in a JSON body under the same name. Help is the
// sentence home shows under the button.
type InstallAction struct {
	Label    string       `json:"label"`
	Method   string       `json:"method"`
	Path     string       `json:"path"`
	Body     []string     `json:"body"`
	Redirect string       `json:"redirect"`
	Help     string       `json:"help"`
	Finish   FinishAction `json:"finish"`
}

// FinishAction is the call that finishes an install: Method and Path,
// with the query parameter Param of the return address sent as the JSON
// field Param. Its answer is {connected, team_name}, or an error code.
type FinishAction struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Param  string `json:"param"`
}

// Advanced is "Use your own Slack app": the settings, the call that
// connects with them, and the link that creates the app.
type Advanced struct {
	Label    string    `json:"label"`
	Settings []Field   `json:"settings"`
	Connect  Action    `json:"connect"`
	Create   CreateApp `json:"create_app"`
}

// StateWord is what a page says for a state: a label, a tone (ok, warn,
// error or info) and a sentence.
type StateWord struct {
	Label string `json:"label"`
	Tone  string `json:"tone"`
	Text  string `json:"text"`
}

// CreateApp is the "create the Slack app" link and the clicks after it.
type CreateApp struct {
	Label string   `json:"label"`
	URL   string   `json:"url"`
	Steps []string `json:"steps"`
}

// Member is the statefs identity that the plugin acts as (SPEC-0002 §4).
// A statefs username is global, so each organization's member has a name
// of its own: UsernameTemplate with {tenant} replaced by the
// organization's slug (the tenant in the acting token's claims).
//
// On Connect the page looks for a member with one of Names in the
// organization's members; if there is none, it adds UsernameTemplate with
// create_only (CreateOnly), so that a name another identity holds is
// refused (identity_exists, answered with OnExists) and never seated. The
// directory answers the member's final name: in a self-service
// organization (one an account made) it is {tenant}.slack-gateway-{tenant}.
// The page mints the enrollment URL for that name and sends the name as
// username, with the URL as enroll_url, in the connect call. The gateway
// takes the name the enrollment answers, and refuses one that is not a
// service member of the organization with one of Names.
type Member struct {
	UsernameTemplate string   `json:"username_template"`
	Names            []string `json:"names"`
	Kind             string   `json:"kind"`
	Caps             []string `json:"caps"`
	CreateOnly       bool     `json:"create_only"`
	OnExists         string   `json:"on_exists"`
	Help             string   `json:"help"`
}

// Field is one setting the admin gives.
type Field struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Type     string `json:"type"` // secret or text
	Pattern  string `json:"pattern"`
	Help     string `json:"help"`
	Required bool   `json:"required"`
}

// Action is one call of the API.
type Action struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Method string `json:"method"`
	Path   string `json:"path"`
	// Body names what the call sends: the settings, and the extra fields.
	Body []string `json:"body,omitempty"`
	// Confirm, when set, is a question to ask before the call.
	Confirm string `json:"confirm,omitempty"`
	// Subject, on the state action, names the field of its answer that the
	// page shows beside the state.
	Subject string `json:"subject,omitempty"`
	// Help says in plain words what the call needs.
	Help string `json:"help,omitempty"`
}

// Link describes what a link is and what the page does to make and end one.
type Link struct {
	Label  string `json:"label"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   []Body `json:"body,omitempty"`
	Notice string `json:"notice,omitempty"`
	Grant  string `json:"grant,omitempty"`
	// GrantKinds are the kinds that go with Grant on a statefs channel with
	// kind rules: what the seat of the plugin writes (SPEC-0008 §5).
	GrantKinds []string `json:"grant_kinds,omitempty"`
	Revoke     string   `json:"revoke,omitempty"`
	Default    string   `json:"default,omitempty"`
}

// Body is one field of a link's body: where its values come from.
type Body struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// Source is where the value comes from: statefs_channels (the display
	// name of the statefs channel the admin picks), statefs_channel_id
	// (the namespace id of that same channel), or the path of a list.
	Source string `json:"source"`
}

// Description answers the description of the Slack plugin.
func Description() Plugin {
	return Plugin{
		Name:        "slack",
		Title:       "Slack",
		Description: "Show statefs channels in Slack channels, public or private, and carry replies back.",
		Version:     3,
		Install: &InstallAction{
			Label: "Add to Slack", Method: "POST", Path: "/v1/slack/install",
			Body: []string{"enroll_url", "username"}, Redirect: "authorize_url",
			Help:   "Slack asks you to allow statefs in your workspace. Then you come back here.",
			Finish: FinishAction{Method: "POST", Path: "/v1/slack/install/finish", Param: "finish"},
		},
		Advanced: Advanced{
			Label: "Use your own Slack app",
			Settings: []Field{
				{Name: "bot_token", Label: "Bot User OAuth Token", Type: "secret", Pattern: "^xoxb-", Required: true,
					Help: "From Install App, after you install it. It starts with xoxb-."},
				{Name: "app_token", Label: "App-level token", Type: "secret", Pattern: "^xapp-", Required: true,
					Help: "From Basic Information, App-Level Tokens (scope connections:write). It starts with xapp-."},
			},
			Connect: Action{Name: "connect", Label: "Connect", Method: "POST", Path: "/v1/slack/connect", Body: []string{"bot_token", "app_token", "enroll_url", "username"}},
			Create: CreateApp{
				Label: "Create the Slack app",
				URL:   "https://api.slack.com/apps?new_app=1&manifest_yaml=" + url.QueryEscape(comments.ReplaceAllString(manifest, "")),
				Steps: []string{
					"Create: pick your workspace and click Create. The command /statefs, the buttons and the events come with the app.",
					"Settings, Socket Mode: turn it on, and generate the app-level token (scope connections:write). Do this before you install the app.",
					"Settings, Install App: Install to Workspace.",
				},
			},
		},
		Member: Member{
			UsernameTemplate: "slack-gateway-{tenant}",
			Names:            []string{"slack-gateway-{tenant}", "{tenant}.slack-gateway-{tenant}"},
			Kind:             "service", Caps: []string{"read", "write"}, CreateOnly: true,
			OnExists: "the name slack-gateway-{tenant} is already used by another identity; remove it or ask an operator",
			Help: "If no member of the organization has one of names, add username_template as a service with create_only: true, and stop on identity_exists with on_exists. " +
				"Mint the enrollment URL for the username that the directory answers (in an organization made by an account it is {tenant}.slack-gateway-{tenant}), " +
				"and send that username with the URL to install or connect.",
		},
		State: Action{Name: "state", Label: "Status", Method: "GET", Path: "/v1/slack", Subject: "team_name"},
		Reconnect: Action{
			Name: "reconnect", Label: "Reconnect", Method: "POST", Path: "/v1/slack/reconnect", Body: []string{"enroll_url", "username"},
			Help: "Any admin can take over the connection. It keeps the Slack tokens and the links. " +
				"Find the member as for Connect (if none of names exists, add username_template as a service with create_only: true), " +
				"mint a new enrollment URL for it as yourself, and send the URL with the member's username. " +
				"The new key makes you the one that the connection depends on. The old key is revoked when the directory lets your token do it (old_key_revoked in the answer).",
		},
		Disconnect:      Action{Name: "disconnect", Label: "Disconnect", Method: "DELETE", Path: "/v1/slack", Confirm: "This ends every link and deletes the stored Slack tokens."},
		OutKinds:        slices.Concat(core.TalkKinds, core.WorkKinds),
		OutKindsDefault: slices.Clone(core.TalkKinds),
		States: map[string]StateWord{
			"connected":    {Label: "Connected", Tone: "ok", Text: "Slack is connected."},
			"paused":       {Label: "Paused", Tone: "warn", Text: "Slack is paused: {sponsor} has not signed in to statefs for 7 days. Ask them to sign in, or click Reconnect to take it over."},
			"disconnected": {Label: "Disconnected", Tone: "error", Text: "Slack is not connected."},
			"pending":      {Label: "Waiting", Tone: "info", Text: "The bridge has not said yet. This takes a few seconds."},
			// The words of ?result=cancelled on the return from Add to Slack.
			// A return with ?finish= is finished by the finish call; its
			// answer, and then GET /v1/slack, say if Slack is connected.
			"cancelled": {Label: "Cancelled", Tone: "info", Text: "You did not allow statefs in Slack. Nothing changed."},
		},
		Reasons: map[string]string{
			"not_member":            "In Slack, type /invite @statefs in #{channel_name}",
			"private":               "The channel #{channel_name} is private, and this workspace approved the Slack app before it could read private channels. Click Add to Slack again; for your own Slack app, update its manifest and install it again.",
			"shared":                "The channel #{channel_name} is shared with another workspace. Pick another channel.",
			"archived":              "The channel #{channel_name} is archived. Pick another channel.",
			"direct_message":        "A direct message cannot be shown. Pick a channel.",
			"channel_taken":         "The Slack channel #{channel_name}, or the statefs channel, is already in another link.",
			"channel_not_found":     "statefs cannot see that Slack channel. Type /invite @statefs in it, then try again.",
			"no_access":             "The bridge cannot read and write this statefs channel. Give slack-gateway write access.",
			"conversation_mismatch": "The statefs channel of this link has another name now. Remove the link and add it again.",
			"not_found":             "The statefs channel or the Slack channel #{channel_name} was not found.",
			"sponsor_inactive":      "Slack is paused: {sponsor} has not signed in to statefs for 7 days. Ask them to sign in, or click Reconnect to take it over.",
			"bridge_removed":        "Slack is disconnected: the admin who connected it is no longer in the organization, and the bridge went with them. Click Reconnect to take it over.",
		},
		Errors: map[string]string{
			"token_invalid":     "Slack did not accept a token. Check that you pasted the bot token (xoxb-) and the app-level token (xapp-) of the same app.",
			"socket_mode_off":   "Socket Mode is off. Turn it on in Settings, Socket Mode, and make the app-level token with the scope connections:write.",
			"team_taken":        "This Slack workspace is already joined to another organization.",
			"enroll_failed":     "The enrollment URL was refused. It works one time and lasts 15 minutes. Make a new one.",
			"bridge_member":     "The organization has no slack-gateway member, or the enrollment URL is for another member. Add the member and make a new enrollment URL for it.",
			"bad_request":       "The request is not correct. Check the fields and try again.",
			"too_many_links":    "This organization has the most links that it can have. Remove a link first.",
			"identity_exists":   "The name of the plugin's member is already used by another identity. Remove it or ask an operator.",
			"not_connected":     "This organization is not connected to Slack.",
			"channel_taken":     "That Slack channel, or that statefs channel, is already in another link.",
			"channel_not_found": "statefs cannot see that Slack channel, or it cannot be linked. Type /invite @statefs in it, then try again.",
			"private":           "That channel is private, and this workspace approved the Slack app before it could read private channels. Click Add to Slack again; for your own Slack app, update its manifest and install it again.",
			"forbidden":         "Only an admin of the organization can do this.",
			"unauthorized":      "The token is not valid or has expired. Sign in again.",
			// The codes of ?result=error&code=<code> on the return from Add to Slack.
			"invalid_state": "This install link was used or has expired. Click Add to Slack again.",
			"oauth_failed":  "Slack did not give statefs the key. Click Add to Slack again.",
			"rate_limited":  "Too many tries at once. Wait a minute, then try again.",
			"internal":      "Something went wrong in the gateway. Click Add to Slack again; if it fails again, ask an operator.",
			// The codes of "talk to agents".
			"code_expired":      "This link was used or has expired. Type /statefs connect in Slack again.",
			"wrong_tenant":      "This Slack workspace belongs to another organization. Change to that organization, and open the link again.",
			"not_a_person":      "Only a person who can read this organization can connect. Ask an admin.",
			"member_taken":      "Your account is connected to another Slack user. Type /statefs disconnect there first.",
			"selection_changed": "The connection of a selected person changed. Look at the list again, and save again.",
			"link_not_found":    "This link does not exist any more.",
			"not_in_channel":    "A selected person is not in the Slack channel of this link. Add them to the channel in Slack, then save again.",
			"names_loading":     "This channel is large, and statefs is still reading its names. Try again later, or search for the person's Slack member ID.",
			"not_member":        "statefs is not in the Slack channel of this link. In Slack, type /invite @statefs in the channel.",
			// The codes of the finish call.
			"install_not_yours":     "Another admin started this install, so statefs did not connect Slack. To connect Slack here, click Add to Slack yourself.",
			"finish_expired":        "This install is finished, or it waited too long. Click Add to Slack again.",
			"enterprise_install":    "statefs cannot be installed in all workspaces of an Enterprise Grid at once. Install it in one workspace.",
			"conversation_mismatch": "That statefs channel has another name now. Load the list of channels again and pick it again.",
		},
		People: peopleActions(),
		LinkPermissions: &LinkPermissions{
			Get:    Call{Method: "GET", Path: "/v1/slack/links/{conversation}/permissions"},
			Set:    Call{Method: "PUT", Path: "/v1/slack/links/{conversation}/permissions", Body: slices.Concat([]string{core.PermTalk, core.PermApprove, core.PermInstruct}, core.SubPerms)},
			Search: Call{Method: "GET", Path: "/v1/slack/links/{conversation}/users?q={q}"},
			Items: []Permission{
				{Name: core.PermTalk, Label: "Talk", Kinds: core.PermKinds(core.PermTalk), Help: "Who can talk to an agent from this Slack channel: with /statefs ask, with a reply in its thread, or with its name at the start of a message. They must connect their statefs account first (/statefs connect)."},
				{Name: core.PermApprove, Label: "Approve", Kinds: core.PermKinds(core.PermApprove), Help: "Who can answer an agent that asks for approval, with the buttons Approve and Refuse in this Slack channel. Give it to few people: anyone who controls their Slack account can approve. It is for normal work, not for deploys or deletes."},
				{Name: core.PermInstruct, Label: "Instruct", Kinds: core.PermKinds(core.PermInstruct), Includes: core.Includes(core.PermInstruct), Help: "Who can tell an agent to do ordinary work from this Slack channel. It includes Talk and Approve. Anyone who controls their Slack account can do it, so give it to few people. It is not for merges, releases or deletes: they have their own settings, below."},
				{Name: core.PermMerge, Label: "Merge", Kinds: core.PermKinds(core.PermMerge), Parent: core.PermInstruct, Help: "Who can approve a merge to a main branch, with a click on a question that needs Merge. They need Instruct too: without it, this setting does nothing. Anyone who controls their Slack account can approve, so give it to few people. Do not choose all connected members unless you accept that each of them can merge."},
				{Name: core.PermRelease, Label: "Release", Kinds: core.PermKinds(core.PermRelease), Parent: core.PermInstruct, Help: "Who can approve a tag, a release or a deploy, with a click on a question that needs Release. They need Instruct too: without it, this setting does nothing. Anyone who controls their Slack account can approve, so give it to few people. Do not choose all connected members unless you accept that each of them can release."},
				{Name: core.PermDelete, Label: "Delete", Kinds: core.PermKinds(core.PermDelete), Parent: core.PermInstruct, Help: "Who can approve a delete of data, a namespace or a resource, with a click on a question that needs Delete. They need Instruct too: without it, this setting does nothing. A delete cannot be undone. Give it to one or two people. Do not choose all connected members unless you accept that each of them can delete."},
			},
		},
		Choices: []Action{{Name: "channels", Label: "Slack channels", Method: "GET", Path: "/v1/slack/channels"}},
		LinkActions: map[string]Link{
			"add": {
				Label: "Show a channel", Method: "POST", Path: "/v1/slack/links",
				Body: []Body{
					{Name: "conversation", Label: "statefs channel", Source: "statefs_channels"},
					{Name: "conversation_id", Label: "statefs channel id", Source: "statefs_channel_id"},
					{Name: "channel", Label: "Slack channel", Source: "/v1/slack/channels"},
				},
				Notice: "Everything in this statefs channel will be visible to everyone who can open the Slack channel; for a public one, that is your whole workspace. What people write in the Slack channel comes into statefs. The list shows the channels that statefs is in: to add one, type /invite @statefs in it.",
				Grant:  "write", GrantKinds: core.BridgeKinds(),
			},
			"remove": {Label: "Stop showing", Method: "DELETE", Path: "/v1/slack/links/{conversation}", Revoke: "write"},
		},
	}
}
