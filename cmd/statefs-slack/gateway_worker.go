package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/quantumwake/statefs/client"
	"github.com/quantumwake/statefs/pkg/identityfile"

	slackadapter "github.com/quantumwake/statefs-slack/internal/adapter/slack"
	statefsadapter "github.com/quantumwake/statefs-slack/internal/adapter/statefs"
	"github.com/quantumwake/statefs-slack/internal/app"
	"github.com/quantumwake/statefs-slack/internal/config"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// gatewayWorker runs one v1 bridge for every connected organization
// (docs/SPEC-0002-hosted.md §5).
func gatewayWorker(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("gateway worker", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", ":8080", "the address of /healthz, /readyz and /metrics")
	directory := fs.String("directory", envOr(envDirectory, ""), "the statefs directory URL ($"+envDirectory+")")
	slackAPI := fs.String("slack-api", envOr(envSlackAPI, "https://slack.com/api"), "the Slack Web API base ($"+envSlackAPI+")")
	durability := fs.String("durability", "async", "async or sync: when a post counts as stored")
	resync := fs.Duration("resync", 30*time.Second, "how often every organization is read again, and the poll that backs up LISTEN")
	recheck := fs.Duration("link-recheck", 5*time.Minute, "how often each link is checked again")
	catchUp := fs.Duration("catch-up", 5*time.Minute, "how often Slack history is read again")
	homeURL := fs.String("home-url", envOr(envHomeURL, ""), "where /statefs connect sends a person, for example https://home.statefs.io; with it, /statefs works in a workspace that has its own Slack app ($"+envHomeURL+")")
	pausedRetry := fs.Duration("paused-retry", 5*time.Minute, "how often the directory is asked again for an organization that is paused because the admin who connected Slack has not signed in")
	if err := fs.Parse(args); err != nil {
		return err
	}
	base := config.Defaults()
	base.Statefs.Directory, base.Statefs.Durability, base.Slack.APIURL = *directory, *durability, *slackAPI
	base.Timing.LinkRecheck, base.Timing.CatchUp = *recheck, *catchUp
	base.Links = []config.Link{{Conversation: "placeholder", Channel: "C0PLACEHOLDER"}} // a worker has no links of its own; each organization brings its own
	if err := base.Validate(); err != nil {
		return fmt.Errorf("gateway worker: %w", err)
	}
	if err := checkHomeURL(*homeURL); err != nil {
		return err
	}
	sealer, err := gatewaySealer()
	if err != nil {
		return err
	}
	store, err := gatewayStore(ctx, false, *resync)
	if err != nil {
		return err
	}
	defer store.Close()

	log := slog.New(slog.NewJSONHandler(stderr, nil))
	factory := orgFactory{base: base, log: log, inbox: store, people: store, admins: statefsadapter.NewAdmins(*directory, nil)}
	if *homeURL != "" {
		check := slackadapter.NewChecker(slackadapter.CheckerConfig{APIURL: *slackAPI})
		factory.desk = core.NewPeopleDesk(store, store, sealer, check, factory.admins, slackadapter.NewReplier(*slackAPI), connectPage(*homeURL), core.SystemClock{}).
			WithAsk(check, store).WithOwnApps()
	}
	sup := app.NewSupervisor(app.SupervisorConfig{Resync: *resync, PausedRetry: *pausedRetry}, store, sealer, factory, core.SystemClock{}, log)

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: sup.Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Info("gateway worker", "listen", *listen, "directory", *directory)

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ran := make(chan error, 1)
	go func() { ran <- sup.Run(ctx) }()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	var cause error
	select {
	case cause = <-ran:
		ran <- cause
	case cause = <-served:
		served <- cause
	case <-ctx.Done():
	}
	stop()
	runErr := <-ran
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	log.Info("stopped")
	return errors.Join(cause, runErr)
}

// orgFactory builds the v1 bridge of one organization from its opened
// secrets: its own statefs client (acting as slack-gateway in that
// organization's tenant), its own Slack client and Socket Mode listener,
// and its own journal. Nothing is shared between organizations.
//
// An organization that Add to Slack installed (Org.HTTPEvents) has no
// Socket Mode connection: its bridge reads the organization's rows of the
// inbox. An organization with its own Slack app keeps Socket Mode. Its
// commands, forms and clicks come on the same connection, and the questions
// and the clicks then wait in the inbox as the others do.
type orgFactory struct {
	base  config.Config
	log   *slog.Logger
	inbox core.Inbox
	// people and admins are for "talk to agents" (SPEC-0005). The list of
	// members of each organization is read with that organization's own
	// seat; admins only bounds the calls of all of them together. people nil
	// turns it off: no message is addressed.
	people core.People
	admins *statefsadapter.Admins
	// desk does /statefs, its form and the buttons of the organizations
	// that have their own Slack app. nil: they have none of these.
	desk *core.PeopleDesk
}

// peopleSweep is how often the worker ends the connections of people who
// left their organization. The rule allows 10 minutes (SPEC-0005 §3).
const peopleSweep = 5 * time.Minute

// agentsEvery is how often the worker writes the agents of each link for
// the form of /statefs ask: a new agent is in it after this time.
const agentsEvery = 20 * time.Second

// addresser builds who decides the address of a message, for one
// organization. self is the username of the gateway's seat.
func (f orgFactory) addresser(spec app.OrgSpec, sc *client.Client, self string, conv core.Conversations, clock core.Clock) *core.Addresser {
	if f.people == nil {
		return nil
	}
	// Nobody is addressed for the time that the organization was paused or
	// disconnected. Its record changes when it is connected again; a bridge
	// that starts while it is still marked as paused ends that pause now.
	since := spec.Org.UpdatedAt
	if spec.Org.State == core.OrgPaused {
		since = clock.Now()
	}
	members := core.NewMemberList(statefsadapter.NewSeatMembers(f.admins, sc.ActingToken), self, clock)
	return core.NewAddresser(core.AddresserConfig{
		Tenant: spec.Org.Tenant, Org: spec.Org.TenantSlug, Team: spec.Org.TeamID, Since: since,
	}, f.people, members, core.NewAgents(conv, clock), clock)
}

// listener answers the driving adapter of an organization's Slack events.
func (f orgFactory) listener(sl *slackadapter.Client, sink *core.Inbound, spec app.OrgSpec, log *slog.Logger) app.Listener {
	// Only a revocation that came through the inbox of an installed
	// organization counts: the socket tells an own app's.
	inbox := slackadapter.NewInboxListener(sl, f.inbox, sink, slackadapter.InboxConfig{
		Tenant: spec.Org.Tenant, Team: spec.Org.TeamID, Log: log, StopOnRevoked: spec.Org.HTTPEvents(), Since: spec.Org.UpdatedAt, Ask: sink.Ask, Decide: sink.Decide,
	})
	if spec.Org.HTTPEvents() {
		return inbox
	}
	socket := slackadapter.ListenerConfig{AppToken: spec.AppToken, Log: log, StopOnRevoked: true}
	if f.desk == nil {
		return slackadapter.NewListener(sl, sink, socket)
	}
	socket.Desk = f.desk
	return app.Join(slackadapter.NewListener(sl, sink, socket), inbox)
}

// buttons tells if a question may show Approve and Refuse. An own Slack app
// must have the command first: an app from before it takes no click.
func (f orgFactory) buttons(sl *slackadapter.Client, org core.Org) func() bool {
	switch {
	case f.people == nil:
		return nil
	case org.HTTPEvents():
		return func() bool { return true }
	case f.desk == nil:
		return nil
	}
	return sl.Commands
}

// Build implements app.Factory.
func (f orgFactory) Build(ctx context.Context, spec app.OrgSpec) (app.Instance, error) {
	id, err := identityfile.Parse(string(spec.Identity))
	if err != nil {
		return nil, fmt.Errorf("slack-gateway's identity of %s: %w", spec.Org.TenantSlug, err)
	}
	cfg := f.base
	cfg.Statefs.Tenant = spec.Org.TenantSlug
	cfg.Links = nil
	for _, l := range spec.Links {
		cfg.Links = append(cfg.Links, config.Link{Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, Kinds: l.Kinds})
	}

	creds := client.Credentials{Identity: &id, Tenant: spec.Org.TenantSlug}
	sc := client.New(cfg.Statefs.Directory, "", nil)
	sc.Credentials = creds
	tail := client.New(cfg.Statefs.Directory, "", &http.Client{})
	tail.Credentials = creds
	identity, membership, err := identityOf(ctx, sc)
	if err != nil {
		return nil, err
	}

	metrics := app.NewMetrics()
	sl := slackClient(cfg, spec.BotToken, metrics.Observe)
	team, err := sl.Team(ctx)
	if err != nil {
		return nil, fmt.Errorf("ask Slack who the bot is: %w", err)
	}
	if team != spec.Org.TeamID {
		return nil, fmt.Errorf("the bot token of %s belongs to another Slack workspace than the one it was connected to", spec.Org.TenantSlug)
	}

	clock := core.SystemClock{}
	conv, links := linkChecker(cfg, sc, tail, sl, metrics.BadRow)
	journal := statefsadapter.NewJournal(sc, statefsadapter.JournalConfig{
		Name: journalName(team), Sync: cfg.Statefs.Durability == "sync", Owner: membership,
	})
	state, err := core.LoadState(ctx, journal, core.MaxPairs, core.PairWindow, core.MaxJournalRows, clock)
	if err != nil {
		return nil, err
	}
	out := core.NewOutbound(core.OutboundConfig{
		Identity: identity, Kinds: cfg.Out.Kinds, MaxBytes: cfg.Out.MaxBytes, State: state, Observe: metrics.Observe,
		Buttons: f.buttons(sl, spec.Org),
	}, conv, sl, journal, clock)
	address := f.addresser(spec, sc, identity, conv, clock)
	in := core.NewInbound(core.InboundConfig{
		Identity: identity, PerUserPerMinute: cfg.In.PerUserPerMinute, MaxBytes: cfg.In.MaxBytes, State: state, Observe: metrics.Observe,
		Address: address, Whisper: sl,
	}, conv, sl, journal, clock)
	log := f.log.With("tenant", spec.Org.Tenant, "slug", spec.Org.TenantSlug, "team", team)
	listener := f.listener(sl, in, spec, log)
	if spec.Org.HTTPEvents() {
		// Their app has channels:join: the bot joins the channel of a new
		// link itself (SPEC-0003 §5).
		links.WithJoin()
	}

	runner := app.NewRunner(app.Config{
		Links: cfg.CoreLinks(), Recheck: cfg.Timing.LinkRecheck, CatchUp: cfg.Timing.CatchUp,
		WaitFor: 30 * time.Second, ShutdownTimeout: 20 * time.Second,
		OnLinkState: spec.Report, StopOnRevoked: true,
	}, app.Parts{
		Checker: links, Out: out, In: in, Waiter: conv, Cursors: state,
		Listener: listener, Metrics: metrics, Clock: clock, Log: log,
	})
	if address == nil {
		return runner, nil
	}
	people := app.Swept{Instance: runner, Chore: "end the connections of people who left", Every: peopleSweep, Sweep: address.Sweep, Log: log}
	return app.Swept{Instance: people, Chore: "list the agents", Every: agentsEvery, Log: log,
		Sweep: func(ctx context.Context) (int, error) { return 0, address.ShareAgents(ctx, in.Running()) }}, nil
}
