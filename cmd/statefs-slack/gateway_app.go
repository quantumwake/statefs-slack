package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strings"

	slackadapter "github.com/quantumwake/statefs-slack/internal/adapter/slack"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// Add to Slack (docs/SPEC-0003-add-to-slack.md): the configuration of the
// statefs Slack app.

// The environment of the Slack app. The two secrets are in the
// environment (the Kubernetes Secret statefs-slack-app fills them), so
// that they do not show in a process list.
const (
	envSlackClientID     = "SLACK_CLIENT_ID"
	envSlackClientSecret = "SLACK_CLIENT_SECRET"
	envSlackSigning      = "SLACK_SIGNING_SECRET"
	envHomeURL           = "STATEFS_SLACK_HOME_URL"
	envPublicURL         = "STATEFS_SLACK_PUBLIC_URL"
)

// appScopes are the bot scopes of the statefs Slack app (SPEC-0003 §5). The
// groups scopes are for private channels that the bot was invited to. No im:*
// or mpim:*.
var appScopes = []string{"channels:read", "channels:history", "channels:join", "groups:read", "groups:history", "chat:write", "chat:write.customize", "users:read", "commands"}

// slackAppFlags is the configuration of the statefs Slack app. The API
// serves the install route and Slack's routes only when ClientID is set.
type slackAppFlags struct {
	ClientID, ClientSecret, SigningSecret string
	// HomeURL is where the callback sends the admin back to; PublicURL is
	// the address Slack reaches the gateway at (the redirect address is
	// PublicURL + /slack/oauth/callback).
	HomeURL, PublicURL string
	// AuthorizeURL is Slack's Allow page ("" is Slack's own); only the end
	// to end test sets it.
	AuthorizeURL string
}

// register adds the flags to fs.
func (f *slackAppFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.ClientID, "slack-client-id", envOr(envSlackClientID, ""), "the client id of the statefs Slack app; Add to Slack is on only when it is set ($"+envSlackClientID+")")
	fs.StringVar(&f.ClientSecret, "slack-client-secret", envOr(envSlackClientSecret, ""), "the client secret of the statefs Slack app; prefer $"+envSlackClientSecret+", which does not show in a process list")
	fs.StringVar(&f.SigningSecret, "slack-signing-secret", envOr(envSlackSigning, ""), "the signing secret of the statefs Slack app; prefer $"+envSlackSigning)
	fs.StringVar(&f.HomeURL, "home-url", envOr(envHomeURL, ""), "where the install callback sends the admin back to, for example https://home.statefs.io ($"+envHomeURL+")")
	fs.StringVar(&f.PublicURL, "public-url", envOr(envPublicURL, ""), "the public address of this gateway, for example https://slack-gw.statefs.io; the redirect address of the Slack app is this and /slack/oauth/callback ($"+envPublicURL+")")
	fs.StringVar(&f.AuthorizeURL, "slack-authorize-url", "", "Slack's Allow page, when it is not Slack's own (the end to end test sets it)")
}

// on tells if Add to Slack is on.
func (f slackAppFlags) on() bool { return f.ClientID != "" }

// checkHomeURL checks home's address ("" is none).
func checkHomeURL(home string) error {
	if home == "" {
		return nil
	}
	if _, err := parseOrigin(home, false); err != nil {
		return fmt.Errorf("--home-url: %w", err)
	}
	return nil
}

// validate checks the flags. Without a client id Add to Slack is off, and
// only home's address can be set. An error never holds a secret.
func (f slackAppFlags) validate() error {
	if !f.on() {
		return checkHomeURL(f.HomeURL)
	}
	var missing []string
	for _, c := range []struct{ flag, value string }{
		{"--slack-client-secret (or $" + envSlackClientSecret + ")", f.ClientSecret},
		{"--slack-signing-secret (or $" + envSlackSigning + ")", f.SigningSecret},
		{"--home-url", f.HomeURL}, {"--public-url", f.PublicURL},
	} {
		if c.value == "" {
			missing = append(missing, c.flag)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("--slack-client-id is set, so Add to Slack needs %s", strings.Join(missing, ", "))
	}
	if err := checkHomeURL(f.HomeURL); err != nil {
		return err
	}
	if _, err := parseOrigin(f.PublicURL, true); err != nil {
		return fmt.Errorf("--public-url: %w", err)
	}
	return nil
}

// parseOrigin checks an address that is an origin: https (or http for a
// local name), a host, no user, and, for a public address, no path.
func parseOrigin(raw string, noPath bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("must be an https URL with a host (http only for a .localhost name)")
	}
	if u.Scheme == "http" && !strings.HasSuffix(u.Hostname(), ".localhost") && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" {
		return nil, errors.New("must be https (http only for a .localhost name)")
	}
	if noPath && strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("must be an origin, with no path")
	}
	return u, nil
}

// callbackURL is the redirect address of the Slack app.
func (f slackAppFlags) callbackURL() string {
	return strings.TrimRight(f.PublicURL, "/") + "/slack/oauth/callback"
}

// oauth builds the adapter of the statefs Slack app.
func (f slackAppFlags) oauth(slackAPI string) *slackadapter.OAuth {
	return slackadapter.NewOAuth(slackadapter.OAuthConfig{
		ClientID: f.ClientID, ClientSecret: f.ClientSecret, SigningSecret: f.SigningSecret,
		RedirectURI: f.callbackURL(), Scopes: appScopes, APIURL: slackAPI, AuthorizeURL: f.AuthorizeURL,
	})
}

// slackApp is what gatewayHandler needs to turn on Add to Slack (oauth and
// installs; nil oauth leaves it off) and "talk to agents" (the rest).
type slackApp struct {
	oauth    core.SlackOAuth
	installs core.Installs
	inbox    core.Inbox
	homeURL  string
	people   core.People
	names    int // the most Slack names that it reads in a minute; 0: core.NamesPerMinute
	slack    core.SlackPeople
	forms    core.AskForms
	noter    core.Noter
	replier  core.Replier
}

// connectPage answers the address of home's page that connects a Slack
// user (docs/api-talk-to-agents.md). The code is in the fragment, so that
// no server's log has it.
func connectPage(homeURL string) func(code, org string) string {
	base := strings.TrimRight(homeURL, "/") + "/plugins/slack/connect#"
	return func(code, org string) string {
		return base + "code=" + url.QueryEscape(code) + "&org=" + url.QueryEscape(org)
	}
}
