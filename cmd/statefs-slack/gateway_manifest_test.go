package main

import (
	"errors"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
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
		if strings.HasPrefix(s, "im:") || strings.HasPrefix(s, "mpim:") {
			t.Errorf("the scope %s reaches direct messages", s)
		}
	}
	events := slices.Clone(m.Settings.Events.Bot)
	slices.Sort(events)
	if !slices.Equal(events, []string{"app_uninstalled", "message.channels", "message.groups", "tokens_revoked"}) {
		t.Errorf("bot_events = %v", events)
	}
	if m.Settings.SocketMode || m.Settings.TokenRotation || m.Settings.OrgDeploy {
		t.Errorf("socket mode %v, token rotation %v, org deploy %v: all must be off", m.Settings.SocketMode, m.Settings.TokenRotation, m.Settings.OrgDeploy)
	}
	if m.Display.Name != "statefs" {
		t.Errorf("name = %q", m.Display.Name)
	}
}

// A workspace gets the same app from both manifests: the one of Add to Slack
// (HTTPS) and the one of an app of its own (Socket Mode). Only what the way
// of the install needs is different: the redirect address, and
// channels:join, which the bridge uses for Add to Slack alone.
func TestBothManifestsGiveTheSameApp(t *testing.T) {
	read := func(file string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile("../../deploy/" + file)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := yaml.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	hosted, own := read("slack-app-manifest-hosted.yaml"), read("slack-app-manifest.yaml")
	for _, part := range []string{"features", "settings", "display_information"} {
		if !reflect.DeepEqual(hosted[part], own[part]) {
			t.Errorf("%s differs:\nhosted %v\nown    %v", part, hosted[part], own[part])
		}
	}
	scopes := func(m map[string]any) []string {
		var out []string
		for _, s := range m["oauth_config"].(map[string]any)["scopes"].(map[string]any)["bot"].([]any) {
			if s != "channels:join" {
				out = append(out, s.(string))
			}
		}
		return out
	}
	if h, o := scopes(hosted), scopes(own); !slices.Equal(h, o) {
		t.Errorf("the scopes differ:\nhosted %v\nown    %v", h, o)
	}
	if commands := own["features"].(map[string]any)["slash_commands"].([]any); len(commands) != 1 {
		t.Errorf("the app of one's own has the commands %v", commands)
	}
}

// The link that creates the app has the whole manifest, without its
// comments.
func TestTheCreateLinkHasTheManifestWithoutComments(t *testing.T) {
	u, err := url.Parse(gatewayhttp.Description().Advanced.Create.URL)
	if err != nil {
		t.Fatal(err)
	}
	sent := u.Query().Get("manifest_yaml")
	file, err := os.ReadFile("../../deploy/slack-app-manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	if err := errors.Join(yaml.Unmarshal([]byte(sent), &got), yaml.Unmarshal(file, &want)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the link creates another app:\n%v\nwant\n%v", got, want)
	}
	if strings.Contains(sent, "# ") || len(u.String()) > 2944 {
		t.Errorf("the link has %d characters:\n%s", len(u.String()), sent)
	}
}
