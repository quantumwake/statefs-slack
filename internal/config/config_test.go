package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const good = `
statefs:
  directory: https://directory.statefs.io
  tenant: community
links:
  - conversation: statefs
    channel: C0123456789
  - conversation: general
    channel: C0987654321
`

func TestDefaultsAndLoad(t *testing.T) {
	cfg, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.Out.MaxBytes != 11000 || cfg.In.PerUserPerMinute != 20 || cfg.In.MaxBytes != 16384 || cfg.Metrics.Listen != ":8080" ||
		cfg.Slack.APIURL != "https://slack.com/api" || cfg.Statefs.Tenant != "community" || len(cfg.Out.Kinds) != 6 || cfg.Out.Kinds[0] != "post.question" || cfg.Out.Kinds[5] != "post.status" {
		t.Fatalf("%+v", cfg)
	}
	if cfg.Timing.PollInterval != 2*time.Second || cfg.Timing.LinkRecheck != 5*time.Minute || cfg.Timing.CatchUp != 5*time.Minute {
		t.Fatalf("%+v", cfg.Timing)
	}
	if l := cfg.CoreLinks(); len(l) != 2 || l[1].Conversation != "general" || l[1].Channel != "C0987654321" {
		t.Fatalf("%+v", l)
	}

	path := filepath.Join(t.TempDir(), "c.yaml")
	_ = os.WriteFile(path, []byte(good), 0o600)
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path + ".missing"); err == nil {
		t.Fatal("Load of a missing file")
	}
	// An empty file is the defaults, and then invalid for want of links.
	empty, err := Parse(nil)
	if err != nil || empty.Validate() == nil {
		t.Fatalf("%v", err)
	}
	if _, err := Parse([]byte("unknown: 1")); err == nil {
		t.Fatal("an unknown key")
	}
	if _, err := Parse([]byte("links: 3")); err == nil {
		t.Fatal("a wrong type")
	}
}

func TestALinkOptsInToKinds(t *testing.T) {
	cfg, _ := Parse([]byte("statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1, kinds: [post.claim, all]}]"))
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if l := cfg.CoreLinks()[0]; len(l.Kinds) != 2 || l.Kinds[0] != "post.claim" {
		t.Fatalf("%+v", l)
	}
}

func TestSetValuesWin(t *testing.T) {
	cfg, _ := Parse([]byte(good + "out:\n  kinds: [post.report]\n  maxBytes: 5000\nin:\n  perUserPerMinute: 3\ntiming:\n  linkRecheck: 15s\n"))
	if cfg.Out.Kinds[0] != "post.report" || cfg.Out.MaxBytes != 5000 || cfg.In.PerUserPerMinute != 3 || cfg.In.MaxBytes != 16384 || cfg.Timing.LinkRecheck != 15*time.Second {
		t.Fatalf("%+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want string
	}{
		"no directory":  {"links: [{conversation: a, channel: C1}]", "statefs.directory"},
		"bad directory": {"statefs: {directory: ftp://x}\nlinks: [{conversation: a, channel: C1}]", "statefs.directory"},
		"no identity":   {"statefs: {directory: http://d, identityFile: ''}\nlinks: [{conversation: a, channel: C1}]", "identityFile"},
		"durability":    {"statefs: {directory: http://d, durability: never}\nlinks: [{conversation: a, channel: C1}]", "durability"},
		"api url":       {"statefs: {directory: http://d}\nslack: {apiURL: nope}\nlinks: [{conversation: a, channel: C1}]", "slack.apiURL"},
		"no links":      {"statefs: {directory: http://d}", "at least one link"},
		"empty link":    {"statefs: {directory: http://d}\nlinks: [{conversation: a}]", "links[0]"},
		"space":         {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: 'C 1'}]", "links[0]"},
		"two on a conv": {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}, {conversation: a, channel: C2}]", "conversation \"a\" is in another link"},
		"two on a chan": {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}, {conversation: b, channel: C1}]", "channel \"C1\" is in another link"},
		"kind":          {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}]\nout: {kinds: [nope]}", "out.kinds"},
		"out bytes":     {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}]\nout: {maxBytes: 20000}", "out.maxBytes"},
		"link kind":     {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1, kinds: [nope]}]", "links[0].kinds"},
		"rate":          {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}]\nin: {perUserPerMinute: 0}", "perUserPerMinute"},
		"in bytes":      {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}]\nin: {maxBytes: 0}", "in.maxBytes"},
		"listen":        {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}]\nmetrics: {listen: nope}", "metrics.listen"},
		"timing":        {"statefs: {directory: http://d}\nlinks: [{conversation: a, channel: C1}]\ntiming: {catchUp: 0s}", "timing.catchUp"},
	}
	for name, c := range cases {
		cfg, err := Parse([]byte(c.yaml))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		err = cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	cfg, _ := Parse([]byte("slack: {apiURL: x}\nin: {perUserPerMinute: 0}"))
	err := cfg.Validate().Error()
	for _, want := range []string{"statefs.directory", "slack.apiURL", "at least one link", "perUserPerMinute"} {
		if !strings.Contains(err, want) {
			t.Errorf("%q is not in %q", want, err)
		}
	}
}

func TestValidateEnroll(t *testing.T) {
	cfg, _ := Parse([]byte("statefs: {directory: http://d}"))
	if err := cfg.ValidateEnroll(); err != nil {
		t.Fatal(err)
	}
	cfg, _ = Parse(nil)
	if err := cfg.ValidateEnroll(); err == nil {
		t.Fatal("no directory")
	}
}

// A gateway link carries the conversation's id from the store to the
// checker; v1's YAML has no such key.
func TestCoreLinksKeepTheConversationID(t *testing.T) {
	cfg := Config{Links: []Link{{Conversation: "talk", ConversationID: "ns-1", Channel: "C1"}}}
	if l := cfg.CoreLinks()[0]; l.ConversationID != "ns-1" {
		t.Fatalf("CoreLinks = %+v", l)
	}
}
