// Package config reads the bridge's configuration file (docs/SPEC.md
// §4.7): a struct with defaults and validation.
//
// Load decodes the file over Defaults, so a key the file leaves out keeps
// its default and a key the file sets, even to 0 or [], keeps the file's
// value. An unknown key is an error. The package reads no environment and
// keeps no global state: cmd calls Load and Validate, then passes the
// parts to the constructors. The Slack tokens are never in this file;
// cmd reads them from the environment.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Config is the configuration file. The YAML keys are in the tags.
type Config struct {
	Statefs Statefs `yaml:"statefs"`
	Slack   Slack   `yaml:"slack"`
	Links   []Link  `yaml:"links"`
	Out     Out     `yaml:"out"`
	In      In      `yaml:"in"`
	Metrics Metrics `yaml:"metrics"`
	Timing  Timing  `yaml:"timing"`
}

// Statefs says where statefs is and where the bridge's key is.
type Statefs struct {
	Directory    string `yaml:"directory"`
	Tenant       string `yaml:"tenant"`       // optional; when the identity is in several tenants
	IdentityFile string `yaml:"identityFile"` // path of the mounted identity file
	Durability   string `yaml:"durability"`   // async or sync
}

// Slack says where the Web API is. The tokens come from the environment.
type Slack struct {
	APIURL string `yaml:"apiURL"` // the end to end test points it at test/fakeslack
}

// Link is one conversation (by display name) and one Slack channel (by
// id).
type Link struct {
	Conversation string `yaml:"conversation"`
	Channel      string `yaml:"channel"`
	// Kinds, when set, replaces out.kinds for this link: the way a link
	// opts in to work kinds (SPEC §4.2 step 4).
	Kinds []string `yaml:"kinds"`
	// ConversationID is the conversation's namespace id when the gateway
	// knows it (home sends it with the name); the link is then checked by
	// the id. v1's YAML has no such key.
	ConversationID string `yaml:"-"`
}

// Out configures conversation to Slack.
type Out struct {
	Kinds    []string `yaml:"kinds"` // the talk kinds by default; "all" or post kinds
	MaxBytes int      `yaml:"maxBytes"`
}

// In configures Slack to conversation.
type In struct {
	PerUserPerMinute int `yaml:"perUserPerMinute"`
	MaxBytes         int `yaml:"maxBytes"`
}

// Metrics says where /metrics, /healthz and /readyz listen.
type Metrics struct {
	Listen string `yaml:"listen"`
}

// Timing holds the intervals that SPEC §4 fixes, so a test can shorten
// them. The defaults are the spec's.
type Timing struct {
	PollInterval time.Duration `yaml:"pollInterval"` // out loop, without a doorbell (2s)
	LinkRecheck  time.Duration `yaml:"linkRecheck"`  // links are checked again (5m)
	CatchUp      time.Duration `yaml:"catchUp"`      // history is read again (5m)
}

// Defaults is the configuration of an empty file. Every default is here
// and nowhere else.
func Defaults() Config {
	return Config{
		Statefs: Statefs{IdentityFile: "/var/run/statefs-slack/identity.json", Durability: "async"},
		Slack:   Slack{APIURL: "https://slack.com/api"},
		Out:     Out{Kinds: slices.Clone(core.TalkKinds), MaxBytes: core.MarkdownBlockBytes},
		In:      In{PerUserPerMinute: 20, MaxBytes: 16384},
		Metrics: Metrics{Listen: ":8080"},
		Timing:  Timing{PollInterval: 2 * time.Second, LinkRecheck: 5 * time.Minute, CatchUp: 5 * time.Minute},
	}
}

// Load decodes the YAML file at path over Defaults. It does not validate.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	return Parse(data)
}

// Parse decodes YAML over Defaults.
func Parse(data []byte) (Config, error) {
	cfg := Defaults()
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	return cfg, nil
}

// Links answers the configured links as core links.
func (c Config) CoreLinks() []core.Link {
	out := make([]core.Link, len(c.Links))
	for i, l := range c.Links {
		out[i] = core.Link{Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, Kinds: l.Kinds}
	}
	return out
}

// maxOutBytes keeps a body, with its cut note, inside the 12,000
// characters of a markdown block.
const maxOutBytes = 11800

// Validate answers every problem, joined, or nil.
func (c Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !httpURL(c.Statefs.Directory) {
		add("statefs.directory: must be an http or https URL")
	}
	if c.Statefs.IdentityFile == "" {
		add("statefs.identityFile: must be set")
	}
	if !slices.Contains([]string{"async", "sync"}, c.Statefs.Durability) {
		add("statefs.durability: must be async or sync")
	}
	if !httpURL(c.Slack.APIURL) {
		add("slack.apiURL: must be an http or https URL")
	}

	if len(c.Links) == 0 {
		add("links: at least one link is required")
	}
	conversations, channels := map[string]bool{}, map[string]bool{}
	for i, l := range c.Links {
		if l.Conversation == "" || l.Channel == "" || strings.ContainsAny(l.Channel, " \t") {
			add("links[%d]: conversation and channel are required (a channel is an id such as C0123456789)", i)
			continue
		}
		if conversations[l.Conversation] {
			add("links[%d]: conversation %q is in another link: each side is in at most one link", i, l.Conversation)
		}
		if channels[l.Channel] {
			add("links[%d]: channel %q is in another link: each side is in at most one link", i, l.Channel)
		}
		conversations[l.Conversation], channels[l.Channel] = true, true
		for _, k := range l.Kinds {
			if k != "all" && !core.IsPostKind(k) {
				add("links[%d].kinds: %q is not \"all\" or a post kind", i, k)
			}
		}
	}

	for _, k := range c.Out.Kinds {
		if k != "all" && !core.IsPostKind(k) {
			add("out.kinds: %q is not \"all\" or a post kind", k)
		}
	}
	if c.Out.MaxBytes < 1 || c.Out.MaxBytes > maxOutBytes {
		add("out.maxBytes: must be 1..%d", maxOutBytes)
	}
	if c.In.PerUserPerMinute < 1 {
		add("in.perUserPerMinute: must be at least 1")
	}
	if c.In.MaxBytes < 1 || c.In.MaxBytes > 1<<20 {
		add("in.maxBytes: must be 1..%d", 1<<20)
	}
	if _, _, err := net.SplitHostPort(c.Metrics.Listen); err != nil {
		add("metrics.listen: must be host:port, such as \":8080\"")
	}
	for name, d := range map[string]time.Duration{
		"timing.pollInterval": c.Timing.PollInterval, "timing.linkRecheck": c.Timing.LinkRecheck, "timing.catchUp": c.Timing.CatchUp,
	} {
		if d <= 0 {
			add("%s: must be positive", name)
		}
	}
	return errors.Join(errs...)
}

// ValidateEnroll answers the problems that matter to the enroll command:
// the directory only.
func (c Config) ValidateEnroll() error {
	if !httpURL(c.Statefs.Directory) {
		return errors.New("statefs.directory: must be an http or https URL")
	}
	return nil
}

func httpURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
