package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The manifest of the statefs Slack app says what the gateway expects: the
// scopes of appScopes, the events and the redirect address of
// production, no Socket Mode, no token rotation.
func TestHostedManifestMatchesTheGateway(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/slack-app-manifest-hosted.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Display struct {
			Name string `yaml:"name"`
		} `yaml:"display_information"`
		Features struct {
			Commands []struct {
				Command string `yaml:"command"`
				URL     string `yaml:"url"`
			} `yaml:"slash_commands"`
		} `yaml:"features"`
		OAuth struct {
			Redirects []string `yaml:"redirect_urls"`
			Scopes    struct {
				Bot []string `yaml:"bot"`
			} `yaml:"scopes"`
		} `yaml:"oauth_config"`
		Settings struct {
			Events struct {
				URL string   `yaml:"request_url"`
				Bot []string `yaml:"bot_events"`
			} `yaml:"event_subscriptions"`
			Interactivity struct {
				On  bool   `yaml:"is_enabled"`
				URL string `yaml:"request_url"`
			} `yaml:"interactivity"`
			SocketMode    bool `yaml:"socket_mode_enabled"`
			TokenRotation bool `yaml:"token_rotation_enabled"`
			OrgDeploy     bool `yaml:"org_deploy_enabled"`
		} `yaml:"settings"`
	}
	if err := yaml.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	prod := slackAppFlags{ClientID: "1.2", ClientSecret: "x", SigningSecret: "y", HomeURL: "https://home.statefs.io", PublicURL: "https://slack-gw.statefs.io"}
	if got := m.OAuth.Redirects; !slices.Equal(got, []string{prod.callbackURL()}) {
		t.Errorf("redirect_urls = %v, want [%s]", got, prod.callbackURL())
	}
	if got, want := m.Settings.Events.URL, "https://slack-gw.statefs.io/slack/events"; got != want {
		t.Errorf("request_url = %s, want %s", got, want)
	}
	if c := m.Features.Commands; len(c) != 1 || c[0].Command != "/statefs" || c[0].URL != "https://slack-gw.statefs.io/slack/commands" {
		t.Errorf("slash_commands = %+v", c)
	}
	if i := m.Settings.Interactivity; !i.On || i.URL != "https://slack-gw.statefs.io/slack/interactions" {
		t.Errorf("interactivity = %+v", i)
	}
	wantScopes := slices.Clone(appScopes)
	slices.Sort(wantScopes)
	got := slices.Clone(m.OAuth.Scopes.Bot)
	slices.Sort(got)
	if !slices.Equal(got, wantScopes) {
		t.Errorf("bot scopes = %v, want %v (appScopes)", got, wantScopes)
	}
	for _, s := range got {
		if strings.HasPrefix(s, "groups:") || strings.HasPrefix(s, "im:") || strings.HasPrefix(s, "mpim:") {
			t.Errorf("the scope %s reaches private channels or direct messages", s)
		}
	}
	events := slices.Clone(m.Settings.Events.Bot)
	slices.Sort(events)
	if !slices.Equal(events, []string{"app_uninstalled", "message.channels", "tokens_revoked"}) {
		t.Errorf("bot_events = %v", events)
	}
	if m.Settings.SocketMode || m.Settings.TokenRotation || m.Settings.OrgDeploy {
		t.Errorf("socket mode %v, token rotation %v, org deploy %v: all must be off", m.Settings.SocketMode, m.Settings.TokenRotation, m.Settings.OrgDeploy)
	}
	if m.Display.Name != "statefs" {
		t.Errorf("name = %q", m.Display.Name)
	}
}
