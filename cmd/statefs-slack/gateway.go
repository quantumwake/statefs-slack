package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/quantumwake/statefs-slack/internal/adapter/gatewayhttp"
	"github.com/quantumwake/statefs-slack/internal/adapter/postgres"
	"github.com/quantumwake/statefs-slack/internal/adapter/seal"
	slackadapter "github.com/quantumwake/statefs-slack/internal/adapter/slack"
	statefsadapter "github.com/quantumwake/statefs-slack/internal/adapter/statefs"
	"github.com/quantumwake/statefs-slack/internal/core"
)

// The environment of the gateway. The secrets are in the environment (a
// Kubernetes Secret fills them), never in a flag, so that they do not show
// in a process list.
const (
	envDatabaseURL = "STATEFS_SLACK_DATABASE_URL"
	envSealingKeys = "STATEFS_SLACK_SEALING_KEYS"   // one "<id>=<base64 32 bytes>" per line
	envSealingID   = "STATEFS_SLACK_SEALING_KEY_ID" // the id of the key that seals
	envDirectory   = "STATEFS_SLACK_DIRECTORY"
	envSlackAPI    = "STATEFS_SLACK_SLACK_API"
	envOrigins     = "STATEFS_SLACK_ORIGINS"
)

// gateway runs the gateway: `gateway api` or `gateway worker`.
func gateway(ctx context.Context, args []string, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("gateway needs a part: api or worker")
	}
	switch args[0] {
	case "api":
		return gatewayAPI(ctx, args[1:], stderr)
	case "worker":
		return gatewayWorker(ctx, args[1:], stderr)
	}
	return fmt.Errorf("unknown gateway part %q (want api or worker)", args[0])
}

func envOr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// gatewayStore migrates (when asked) and opens the gateway's Postgres.
func gatewayStore(ctx context.Context, migrate bool, poll time.Duration) (*postgres.Store, error) {
	dsn := strings.TrimSpace(os.Getenv(envDatabaseURL))
	if dsn == "" {
		return nil, fmt.Errorf("%s must be set to the Postgres connection string", envDatabaseURL)
	}
	if migrate {
		if err := postgres.Migrate(ctx, dsn); err != nil {
			return nil, err
		}
	}
	return postgres.Open(ctx, postgres.Config{DSN: dsn, PollInterval: poll})
}

// gatewaySealer builds the sealer from the key ring in the environment.
func gatewaySealer() (*seal.Sealer, error) {
	keys, err := seal.ParseKeys(os.Getenv(envSealingKeys))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envSealingKeys, err)
	}
	id := strings.TrimSpace(os.Getenv(envSealingID))
	if id == "" {
		return nil, fmt.Errorf("%s must name the key that seals", envSealingID)
	}
	return seal.New(id, keys)
}

// splitList reads "a, b,c" as a list.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// gatewayAPI serves the API that home calls (docs/SPEC-0002-hosted.md §3).
func gatewayAPI(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("gateway api", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", ":8080", "the address of the API")
	directory := fs.String("directory", envOr(envDirectory, ""), "the statefs directory URL, which checks the acting tokens ($"+envDirectory+")")
	slackAPI := fs.String("slack-api", envOr(envSlackAPI, "https://slack.com/api"), "the Slack Web API base ($"+envSlackAPI+")")
	origins := fs.String("origins", envOr(envOrigins, ""), "the browser origins that may call the API, comma separated ($"+envOrigins+")")
	migrate := fs.Bool("migrate", true, "apply the database migrations at start")
	maxBody := fs.Int64("max-body", 64<<10, "the largest request body in bytes")
	linkWait := fs.Duration("link-wait", 10*time.Second, "how long adding a link waits for the worker's word")
	maxLinks := fs.Int("max-links", core.DefaultMaxLinks, "the most links one organization may have")
	changes := fs.Int("changes-per-minute", 30, "the most changes (connect, links, disconnect) one organization makes a minute, on each replica")
	names := fs.Int("slack-names-per-minute", core.NamesPerMinute, "the most Slack names that this replica reads for one workspace in a minute; Slack counts all replicas together, so divide 80 by their number")
	hops := fs.Int("trusted-proxy-hops", 1, "how many proxies in front of the API add themselves to X-Forwarded-For (1: the ingress); the client address of the install callback's limit is the address the outermost of them added; 0 uses the TCP peer")
	var appFlags slackAppFlags
	appFlags.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !strings.HasPrefix(*directory, "http://") && !strings.HasPrefix(*directory, "https://") {
		return fmt.Errorf("--directory (or $%s) must be an http or https URL", envDirectory)
	}
	if err := appFlags.validate(); err != nil {
		return err
	}
	if *names < 1 {
		return errors.New("--slack-names-per-minute must be 1 or more")
	}
	if *hops < 0 {
		return errors.New("--trusted-proxy-hops must be 0 or more")
	}
	sealer, err := gatewaySealer()
	if err != nil {
		return err
	}
	store, err := gatewayStore(ctx, *migrate, 0)
	if err != nil {
		return err
	}
	defer store.Close()

	log := slog.New(slog.NewJSONHandler(stderr, nil))
	check := slackadapter.NewChecker(slackadapter.CheckerConfig{APIURL: *slackAPI})
	var sa *slackApp
	if appFlags.HomeURL != "" {
		sa = &slackApp{
			inbox: store, homeURL: appFlags.HomeURL, names: *names,
			people: store, slack: check, forms: check, noter: check, replier: slackadapter.NewReplier(*slackAPI),
		}
		if appFlags.on() {
			sa.oauth, sa.installs = appFlags.oauth(*slackAPI), store
		}
	}
	handler := gatewayHandler(gatewayhttp.Config{
		Origins: splitList(*origins), MaxBody: *maxBody, LinkWait: *linkWait, Ready: store.Ping, Log: log,
		ChangesPerMinute: *changes, MaxLinks: *maxLinks, TrustedProxyHops: *hops,
	}, *directory, check, store, sealer, core.SystemClock{}, sa)

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute}
	log.Info("gateway api", "listen", *listen, "origins", splitList(*origins), "directory", *directory, "add_to_slack", appFlags.on())
	return serveUntil(ctx, srv, ln, log)
}

// gatewayHandler joins the API's parts. Every call to the directory goes
// to directory, the configured URL: Admins checks the acting token and
// lists the members with it, and the Enroller takes only the token of an
// enrollment URL and refuses a URL of another host. The directory names
// slack-gateway's identity (a self-service tenant prefixes it), so the key
// is made before the name is known (statefsadapter.NewBridgeKey) and
// core.Connect checks the name the enrollment answers.
//
// A non-nil sa turns on "talk to agents" (SPEC-0005): the connected people
// and the permissions. With sa.oauth it also turns on Add to Slack
// (SPEC-0003): the install, which enrolls the same way connect does and
// takes the same enrollment URLs, Slack's callback, Slack's events, and the
// /statefs command of the statefs Slack app. A workspace with its own app
// sends the command to the worker.
func gatewayHandler(cfg gatewayhttp.Config, directory string, check core.SlackCheck, orgs core.Orgs, sealer core.Sealer, clock core.Clock, sa *slackApp) http.Handler {
	admins := statefsadapter.NewAdmins(directory, nil)
	enroller := statefsadapter.NewEnroller(nil, statefsadapter.EnrollerConfig{Directory: directory})
	if sa != nil && sa.oauth != nil {
		cfg.Install = core.NewInstaller(orgs, sealer, admins, enroller, sa.installs, sa.inbox, sa.oauth, statefsadapter.NewBridgeKey, clock).
			WithDirectory(directory).WithRevoker(statefsadapter.NewRevoker(directory, nil))
		cfg.Events = core.NewEvents(orgs, sa.inbox, sa.oauth, clock)
		cfg.HomeURL = sa.homeURL
	}
	if sa != nil && sa.people != nil {
		cfg.People = core.NewPeopleDesk(orgs, sa.people, sealer, sa.slack, admins, sa.replier, connectPage(sa.homeURL), clock).WithNamesPerMinute(cmp.Or(sa.names, core.NamesPerMinute)).WithAsk(sa.forms, sa.inbox).WithNotes(sa.noter)
	}
	return gatewayhttp.New(cfg, admins,
		core.NewConnect(orgs, sealer, check, admins, enroller, statefsadapter.NewBridgeKey, clock).WithRevoker(statefsadapter.NewRevoker(directory, nil)),
		core.NewLinkAdmin(orgs, sealer, check, clock))
}

// serveUntil serves until ctx ends, then stops the server gracefully.
func serveUntil(ctx context.Context, srv *http.Server, ln net.Listener, log *slog.Logger) error {
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	err := srv.Shutdown(stop)
	<-served
	log.Info("stopped", "err", err)
	return err
}
