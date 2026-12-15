package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/quantumwake/statefs/client"

	slackadapter "github.com/quantumwake/statefs-slack/internal/adapter/slack"
	statefsadapter "github.com/quantumwake/statefs-slack/internal/adapter/statefs"
	"github.com/quantumwake/statefs-slack/internal/config"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// loadConfig reads and validates the configuration file.
func loadConfig(path string) (config.Config, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return cfg, err
	}
	if err := cfg.Validate(); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// tokens reads the Slack tokens from the environment. They are never
// read from the configuration file and never printed.
func tokens() (bot, app string, err error) {
	bot, app = strings.TrimSpace(os.Getenv(envBotToken)), strings.TrimSpace(os.Getenv(envAppToken))
	switch {
	case !strings.HasPrefix(bot, "xoxb-"):
		return "", "", fmt.Errorf("%s must be set to the bot token (xoxb-…)", envBotToken)
	case !strings.HasPrefix(app, "xapp-"):
		return "", "", fmt.Errorf("%s must be set to the app-level token (xapp-…)", envAppToken)
	}
	return bot, app, nil
}

// statefsClients builds the statefs client of the bridge's identity, and a
// second one with no timeout for the live tail.
func statefsClients(cfg config.Config) (c, tail *client.Client) {
	creds := client.Credentials{KeyFile: cfg.Statefs.IdentityFile, Tenant: cfg.Statefs.Tenant}
	c = client.New(cfg.Statefs.Directory, "", nil)
	c.Credentials = creds
	tail = client.New(cfg.Statefs.Directory, "", &http.Client{})
	tail.Credentials = creds
	return c, tail
}

// identityOf answers the bridge's own identity, the writer stamp of its
// rows (core.IsOwnRow), and its membership in the tenant, the owner of
// its journal.
func identityOf(ctx context.Context, c *client.Client) (sub, membership string, err error) {
	who, err := c.Whoami(ctx)
	if err != nil {
		return "", "", fmt.Errorf("sign in to statefs: %w", statefsadapter.Refusal(err))
	}
	sub, _ = who.Claims["sub"].(string)
	if sub == "" {
		return "", "", fmt.Errorf("statefs did not say who the bridge is (no sub claim)")
	}
	membership, _ = who.Claims["membership"].(string)
	if membership == "" {
		return "", "", fmt.Errorf("statefs did not say the bridge's membership (no membership claim): the bridge must be a member of the tenant")
	}
	return sub, membership, nil
}

// journalName is the display name of the bridge's journal namespace.
func journalName(team string) string { return "statefs-slack/" + team + "/journal" }

// slackClient builds the Slack Web API client. Each 429 that a history
// or replies read waits for is observed for the link of its channel, when
// observe is set.
func slackClient(cfg config.Config, bot string, observe core.Observer) *slackadapter.Client {
	byChannel := map[string]core.Link{}
	for _, l := range cfg.CoreLinks() {
		byChannel[l.Channel] = l
	}
	return slackadapter.NewClient(slackadapter.ClientConfig{
		APIURL: cfg.Slack.APIURL, BotToken: bot,
		OnRateLimited: func(channel string) {
			if observe != nil {
				observe(core.Observation{Link: byChannel[channel], What: core.ObsInRateLimited})
			}
		},
	})
}

// links builds the link checker on the real adapters.
func linkChecker(cfg config.Config, c, tail *client.Client, sl core.Slack, onBad func()) (core.Conversations, *core.Links) {
	conv := statefsadapter.NewConversations(c, statefsadapter.ConversationsConfig{
		Tail: tail, PollInterval: cfg.Timing.PollInterval, OnBadRow: onBad, Sync: cfg.Statefs.Durability == "sync",
	})
	return conv, core.NewLinks(conv, sl)
}
