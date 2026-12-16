package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	slackadapter "github.com/quantumwake/statefs-slack/internal/adapter/slack"
	statefsadapter "github.com/quantumwake/statefs-slack/internal/adapter/statefs"
	"github.com/quantumwake/statefs-slack/internal/app"
	"github.com/quantumwake/statefs-slack/internal/config"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// runBridge runs the bridge (docs/SPEC.md).
func runBridge(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfig, "the configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := loadConfig(*path)
	if err != nil {
		return err
	}
	bot, appToken, err := tokens()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	return serve(ctx, cfg, bot, appToken, log)
}

// serve builds the parts of a valid configuration and runs them.
func serve(ctx context.Context, cfg config.Config, bot, appToken string, log *slog.Logger) error {
	metrics := app.NewMetrics()
	clock := core.SystemClock{}

	sc, tail := statefsClients(cfg)
	identity, membership, err := identityOf(ctx, sc)
	if err != nil {
		return err
	}
	sl := slackClient(cfg, bot, metrics.Observe)
	team, err := sl.Team(ctx)
	if err != nil {
		return fmt.Errorf("ask Slack who the bot is: %w", err)
	}

	conv, links := linkChecker(cfg, sc, tail, sl, metrics.BadRow)
	journal := statefsadapter.NewJournal(sc, statefsadapter.JournalConfig{
		Name: journalName(team), Sync: cfg.Statefs.Durability == "sync", Owner: membership,
	})
	state, err := core.LoadState(ctx, journal, core.MaxPairs, core.PairWindow, core.MaxJournalRows, clock)
	if err != nil {
		return err
	}

	out := core.NewOutbound(core.OutboundConfig{
		Identity: identity, Kinds: cfg.Out.Kinds, MaxBytes: cfg.Out.MaxBytes, State: state, Observe: metrics.Observe,
	}, conv, sl, journal, clock)
	in := core.NewInbound(core.InboundConfig{
		Identity: identity, PerUserPerMinute: cfg.In.PerUserPerMinute, MaxBytes: cfg.In.MaxBytes, State: state, Observe: metrics.Observe,
	}, conv, sl, journal, clock)
	listener := slackadapter.NewListener(sl, in, slackadapter.ListenerConfig{AppToken: appToken, Log: log})

	runner := app.NewRunner(app.Config{
		Links: cfg.CoreLinks(), Recheck: cfg.Timing.LinkRecheck, CatchUp: cfg.Timing.CatchUp,
		WaitFor: 30 * time.Second, ShutdownTimeout: 20 * time.Second,
	}, app.Parts{
		Checker: links, Out: out, In: in, Waiter: conv, Cursors: state,
		Listener: listener, Metrics: metrics, Clock: clock, Log: log,
	})

	ln, err := net.Listen("tcp", cfg.Metrics.Listen)
	if err != nil {
		return err
	}
	log.Info("running", "listen", cfg.Metrics.Listen, "identity", identity, "team", team, "links", len(cfg.Links), "journal", journalName(team))
	err = runner.Run(ctx, ln)
	log.Info("stopped", "err", err)
	return err
}
