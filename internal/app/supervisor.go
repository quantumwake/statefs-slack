package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// OrgSpec is everything a factory needs to build the bridge of one
// organization: its record, its opened secrets and its links. The secrets
// live in this value and in the bridge built from it, and nowhere else.
type OrgSpec struct {
	Org core.Org
	// BotToken is the xoxb- token. AppToken is the xapp- token of an
	// organization with its own Slack app (Socket Mode), and empty for an
	// organization that Add to Slack installed (Org.HTTPEvents): its events
	// come from the inbox.
	BotToken, AppToken string
	Identity           []byte
	Links              []core.Link
	// Report tells how a link stands: reason "" when it runs, else the
	// word of its refusal. The Supervisor stores it.
	Report func(l core.Link, reason string)
}

// Instance is the running bridge of one organization (a *Runner).
type Instance interface {
	// Work runs until ctx ends or the bridge fails. It answers nil after a
	// clean stop, and an error that wraps core.ErrAuthRevoked when Slack no
	// longer accepts the organization's tokens.
	Work(ctx context.Context) error
}

// Factory builds the bridge of one organization. cmd implements it with
// the real adapters; this package builds none of them. Build answers an
// error that wraps core.ErrAuthRevoked when Slack refuses the tokens at
// once.
type Factory interface {
	Build(ctx context.Context, spec OrgSpec) (Instance, error)
}

// SupervisorConfig configures Supervisor.
type SupervisorConfig struct {
	// Resync is how often the Supervisor reads every record again, as the
	// fallback of Watch (30 s).
	Resync time.Duration
	// RetryMin and RetryMax bound the wait before an organization's bridge
	// is started again after it failed (5 s, 5 min).
	RetryMin, RetryMax time.Duration
	// StopTimeout bounds how long a stop waits for a bridge (30 s).
	StopTimeout time.Duration
	// PausedRetry is how long the Supervisor waits before it asks the
	// directory again for a bridge that is paused (core.OrgPaused), because
	// the sponsor of its seat has not signed in (5 min).
	PausedRetry time.Duration
}

// Supervisor runs one bridge for each connected organization of an Orgs
// store (docs/SPEC-0002-hosted.md §5). It starts, restarts and stops a
// bridge as the records change, and keeps the organizations apart: a
// failure, a refusal or a panic of one organization's bridge ends that
// bridge only.
type Supervisor struct {
	cfg     SupervisorConfig
	orgs    core.Orgs
	sealer  core.Sealer
	factory Factory
	clock   core.Clock
	log     *slog.Logger

	watching atomic.Bool
	restarts atomic.Int64

	mu       sync.Mutex
	entries  map[string]*entry // tenant → its bridge
	reported map[string]string // tenant\x00conversation → last state stored

	stopping sync.WaitGroup // the stops still waiting for their bridge
}

// entry is the bridge of one organization.
type entry struct {
	sig    string
	cancel context.CancelFunc
	done   chan struct{}

	// set by the bridge's goroutine before it closes done
	failed  bool
	paused  bool // it stopped because the directory refused its seat: sponsor_inactive
	retryAt time.Time
	wait    time.Duration
	running atomic.Bool
}

// NewSupervisor builds a Supervisor.
func NewSupervisor(cfg SupervisorConfig, orgs core.Orgs, sealer core.Sealer, factory Factory, clock core.Clock, log *slog.Logger) *Supervisor {
	if cfg.Resync <= 0 {
		cfg.Resync = 30 * time.Second
	}
	if cfg.RetryMin <= 0 {
		cfg.RetryMin = 5 * time.Second
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = 5 * time.Minute
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = 30 * time.Second
	}
	if cfg.PausedRetry <= 0 {
		cfg.PausedRetry = 5 * time.Minute
	}
	if log == nil {
		log = slog.Default()
	}
	return &Supervisor{
		cfg: cfg, orgs: orgs, sealer: sealer, factory: factory, clock: clock, log: log,
		entries: map[string]*entry{}, reported: map[string]string{},
	}
}

// Running answers how many organizations have a bridge that runs now.
func (s *Supervisor) Running() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.entries {
		if e.running.Load() {
			n++
		}
	}
	return n
}

// ErrNotWatching is why /readyz says not ready: the Supervisor does not
// yet hear of changes.
var ErrNotWatching = errors.New("the supervisor does not watch the store yet")

// Ready answers nil once the Supervisor watches the store.
func (s *Supervisor) Ready() error {
	if !s.watching.Load() {
		return ErrNotWatching
	}
	return nil
}

// Handler serves /healthz, /readyz and /metrics.
func (s *Supervisor) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if err := s.Ready(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		have := len(s.entries)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		fmt.Fprintf(w, "# HELP statefs_slack_gateway_orgs_running Organizations whose bridge runs now.\n# TYPE statefs_slack_gateway_orgs_running gauge\nstatefs_slack_gateway_orgs_running %d\n", s.Running())
		fmt.Fprintf(w, "# HELP statefs_slack_gateway_orgs_started Organizations that have a bridge, running or waiting to start again.\n# TYPE statefs_slack_gateway_orgs_started gauge\nstatefs_slack_gateway_orgs_started %d\n", have)
		fmt.Fprintf(w, "# HELP statefs_slack_gateway_restarts_total Bridges started after the first start of an organization.\n# TYPE statefs_slack_gateway_restarts_total counter\nstatefs_slack_gateway_restarts_total %d\n", s.restarts.Load())
	})
	return mux
}

// Run reads the store, starts a bridge for each connected organization,
// and keeps them in line with the records until ctx ends. It stops every
// bridge before it answers. It answers an error only when the store
// cannot be watched.
func (s *Supervisor) Run(ctx context.Context) error {
	changes, err := s.orgs.Watch(ctx)
	if err != nil {
		return fmt.Errorf("watch the organizations: %w", err)
	}
	s.watching.Store(true)
	defer s.watching.Store(false)
	defer s.stopAll()

	s.resync(ctx)
	tick := time.NewTicker(s.cfg.Resync)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case tenant, ok := <-changes:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("the watch of the organizations ended")
			}
			s.reconcile(ctx, tenant)
		case <-tick.C:
			s.resync(ctx)
		}
	}
}

// resync brings every organization in line, and stops the bridge of a
// tenant that has no record any more.
func (s *Supervisor) resync(ctx context.Context) {
	all, err := s.orgs.All(ctx)
	if err != nil {
		s.log.Warn("could not read the organizations; will try again", "err", err)
		return
	}
	seen := map[string]bool{}
	for _, o := range all {
		seen[o.Tenant] = true
		s.reconcile(ctx, o.Tenant)
	}
	s.mu.Lock()
	var gone []string
	for tenant := range s.entries {
		if !seen[tenant] {
			gone = append(gone, tenant)
		}
	}
	s.mu.Unlock()
	for _, tenant := range gone {
		s.stop(tenant)
	}
}

// signature says what a bridge was built from, so that a record that
// changed in a way that matters is told from one that did not (a link's
// state is the bridge's own word and is left out; so is the organization's
// state, because connected and paused are one bridge, and the Supervisor
// itself moves an organization between them).
func signature(o core.Org, links []core.LinkRecord) string {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(o.Tenant), []byte(o.TenantSlug), []byte(o.TeamID), o.SealedBotToken, o.SealedAppToken, o.SealedIdentity} {
		fmt.Fprintf(h, "%d:", len(part))
		h.Write(part)
	}
	rows := make([]string, len(links))
	for i, l := range links {
		rows[i] = strings.Join([]string{l.Conversation, l.Channel, strings.Join(l.Kinds, ",")}, "\x00")
	}
	sort.Strings(rows)
	for _, r := range rows {
		fmt.Fprintf(h, "%d:%s", len(r), r)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// reconcile brings one organization's bridge in line with its record: it
// starts it, restarts it when the record changed, or stops it.
func (s *Supervisor) reconcile(ctx context.Context, tenant string) {
	if ctx.Err() != nil {
		return
	}
	org, err := s.orgs.Get(ctx, tenant)
	switch {
	case errors.Is(err, core.ErrNotFound):
		s.stop(tenant)
		return
	case err != nil:
		s.log.Warn("could not read an organization; will try again", "tenant", tenant, "err", err)
		return
	}
	if org.State != core.OrgConnected && org.State != core.OrgPaused {
		s.stop(tenant)
		return
	}
	links, err := s.orgs.Links(ctx, tenant)
	if err != nil {
		s.log.Warn("could not read the links of an organization; will try again", "tenant", tenant, "err", err)
		return
	}
	sig := signature(org, links)

	s.mu.Lock()
	e := s.entries[tenant]
	s.mu.Unlock()
	if e != nil && e.sig == sig {
		select {
		case <-e.done:
			// It stopped by itself: start it again, but not before its wait.
			if s.clock.Now().Before(e.retryAt) {
				return
			}
		default:
			s.restorePending(ctx, tenant, links)
			return // it runs, and nothing that matters changed
		}
	}
	var stopped <-chan struct{}
	if e != nil {
		stopped = s.stop(tenant)
	}
	s.start(ctx, org, links, sig, e, stopped)
}

// start runs the bridge of an organization in a goroutine of its own.
// previous is the entry it replaces, for the retry wait. When stopped is
// not nil, the new bridge is built only after it closes: the old bridge of
// the organization has stopped, or its StopTimeout has passed. The wait is
// in the new bridge's goroutine, so it holds back no other organization.
func (s *Supervisor) start(ctx context.Context, org core.Org, links []core.LinkRecord, sig string, previous *entry, stopped <-chan struct{}) {
	bctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e := &entry{sig: sig, cancel: cancel, done: make(chan struct{}), wait: s.cfg.RetryMin}
	if previous != nil {
		s.restarts.Add(1)
		switch {
		case previous.sig == sig && previous.paused:
			e.wait = s.cfg.PausedRetry
		case previous.sig == sig && previous.failed:
			e.wait = min(previous.wait*2, s.cfg.RetryMax)
		}
	}
	s.mu.Lock()
	s.entries[org.Tenant] = e
	for key := range s.reported {
		if strings.HasPrefix(key, org.Tenant+"\x00") {
			delete(s.reported, key) // a new bridge reports every link again
		}
	}
	s.mu.Unlock()

	go func() {
		defer close(e.done)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				e.fail(s.clock, fmt.Errorf("panic: %v", r), s.log, org)
			}
		}()
		if stopped != nil {
			<-stopped
		}
		if bctx.Err() != nil {
			return // stopped while it waited for the old bridge
		}
		err := s.runOrg(bctx, org, links, e)
		switch {
		case err == nil || bctx.Err() != nil:
		case errors.Is(err, core.ErrAuthRevoked):
			s.markDisconnected(org, err)
		case errors.Is(err, core.ErrSponsorInactive):
			s.markPaused(org, err)
			e.pause(s.clock, s.cfg.PausedRetry)
		case errors.Is(err, core.ErrBridgeRemoved):
			s.markBridgeRemoved(org, err)
		default:
			e.fail(s.clock, err, s.log, org)
		}
	}()
}

// fail notes that a bridge stopped by itself, and when it may start again.
func (e *entry) fail(clock core.Clock, err error, log *slog.Logger, org core.Org) {
	e.failed, e.retryAt = true, clock.Now().Add(e.wait)
	log.Warn("an organization's bridge stopped; it will start again", "tenant", org.Tenant, "slug", org.TenantSlug, "team", org.TeamID, "err", err, "in", e.wait)
}

// pause notes that a bridge stopped because the directory refuses its
// seat, and that it asks again after wait.
func (e *entry) pause(clock core.Clock, wait time.Duration) {
	e.failed, e.paused, e.wait, e.retryAt = true, true, wait, clock.Now().Add(wait)
}

// runOrg opens the secrets, builds the bridge and runs it.
func (s *Supervisor) runOrg(ctx context.Context, org core.Org, links []core.LinkRecord, e *entry) error {
	bot, err := s.sealer.Open(org.Tenant, core.FieldBotToken, org.SealedBotToken)
	if err != nil {
		return fmt.Errorf("open the bot token: %w", err)
	}
	// An organization that Add to Slack installed has no app-level token:
	// its events come from the inbox, and AppToken stays empty.
	var app []byte
	if !org.HTTPEvents() {
		var err error
		if app, err = s.sealer.Open(org.Tenant, core.FieldAppToken, org.SealedAppToken); err != nil {
			return fmt.Errorf("open the app token: %w", err)
		}
	}
	identity, err := s.sealer.Open(org.Tenant, core.FieldIdentity, org.SealedIdentity)
	if err != nil {
		return fmt.Errorf("open the identity: %w", err)
	}
	spec := OrgSpec{
		Org: org, BotToken: string(bot), AppToken: string(app), Identity: identity,
		Report: func(l core.Link, reason string) { s.reportLink(org.Tenant, l, reason) },
	}
	for _, l := range links {
		spec.Links = append(spec.Links, l.Link())
	}
	inst, err := s.factory.Build(ctx, spec)
	if err != nil {
		return err
	}
	s.log.Info("an organization's bridge runs", "tenant", org.Tenant, "slug", org.TenantSlug, "team", org.TeamID, "links", len(links))
	if org.State == core.OrgPaused {
		s.markRecovered(org)
	}
	e.running.Store(true)
	defer e.running.Store(false)
	return inst.Work(ctx)
}

// reportLink stores how a link stands, once for each change.
func (s *Supervisor) reportLink(tenant string, l core.Link, reason string) {
	state := core.LinkRunning
	if reason != "" {
		state = core.LinkRefused
	}
	key := tenant + "\x00" + l.Conversation
	s.mu.Lock()
	same := s.reported[key] == state+"\x00"+reason
	s.reported[key] = state + "\x00" + reason
	s.mu.Unlock()
	if same {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.orgs.SetLinkState(ctx, tenant, l.Conversation, state, reason); err != nil && !errors.Is(err, core.ErrNotFound) {
		s.log.Warn("could not store a link's state", "tenant", tenant, "conversation", l.Conversation, "err", err)
		s.mu.Lock()
		delete(s.reported, key) // say it again at the next change
		s.mu.Unlock()
	}
}

// restorePending writes the bridge's last word onto a link that is stored
// as pending although the running bridge already reported it: a link that
// was removed and added again, the same, before the Supervisor looked
// again. The bridge did not change, so it will not report the link again,
// and the link would stay pending for ever.
func (s *Supervisor) restorePending(ctx context.Context, tenant string, links []core.LinkRecord) {
	for _, l := range links {
		if l.State != core.LinkPending {
			continue
		}
		key := tenant + "\x00" + l.Conversation
		s.mu.Lock()
		word, ok := s.reported[key]
		s.mu.Unlock()
		if !ok {
			continue // the bridge has not said yet: it will
		}
		state, reason, _ := strings.Cut(word, "\x00")
		if err := s.orgs.SetLinkState(ctx, tenant, l.Conversation, state, reason); err != nil && !errors.Is(err, core.ErrNotFound) {
			s.log.Warn("could not store a link's state", "tenant", tenant, "conversation", l.Conversation, "err", err)
		}
	}
}

// markDisconnected records that Slack no longer accepts an organization's
// tokens. It does so only when the record still holds the tokens that the
// bridge ran with: an admin who connected again in the meantime is not
// disconnected by the old bridge's failure. The check and the change are
// one conditional write (Orgs.SetStateIf), so a new connection cannot
// land between them.
func (s *Supervisor) markDisconnected(org core.Org, cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const reason = "Slack no longer accepts the tokens (they were revoked or the app was removed): connect again"
	err := s.orgs.SetStateIf(ctx, org.Tenant, org.SealedBotToken, org.SealedAppToken, org.SealedIdentity, core.OrgDisconnected, reason)
	switch {
	case errors.Is(err, core.ErrNotFound):
		s.log.Info("an old bridge's tokens were revoked; the organization was connected again or removed meanwhile, and is left alone", "tenant", org.Tenant, "slug", org.TenantSlug)
	case err != nil:
		s.log.Warn("could not mark an organization disconnected", "tenant", org.Tenant, "err", err)
	default:
		s.log.Warn("an organization's Slack tokens were revoked; the organization is disconnected", "tenant", org.Tenant, "slug", org.TenantSlug, "team", org.TeamID, "cause", cause)
	}
}

// setState moves an organization to a state, only while the record still
// holds the secrets that the bridge ran with (Orgs.SetStateIf). It tells
// whether the record was changed.
func (s *Supervisor) setState(org core.Org, state, reason string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := s.orgs.SetStateIf(ctx, org.Tenant, org.SealedBotToken, org.SealedAppToken, org.SealedIdentity, state, reason)
	switch {
	case errors.Is(err, core.ErrNotFound):
		s.log.Info("an old bridge's word came late; the organization was connected again or removed meanwhile, and is left alone", "tenant", org.Tenant, "slug", org.TenantSlug, "state", state)
	case err != nil:
		s.log.Warn("could not store an organization's state", "tenant", org.Tenant, "state", state, "err", err)
	default:
		return true
	}
	return false
}

// markPaused records that the directory refuses the bridge's seat, because
// the sponsor of the seat (the admin who connected Slack) has not signed in
// to statefs within the directory's sponsor_max_idle. Nothing is lost: the
// tokens and the links stay, and the bridge starts again by itself when the
// directory accepts the seat. It writes only on a change, so a bridge that
// is paused for days does not write every few minutes.
func (s *Supervisor) markPaused(org core.Org, cause error) {
	if org.State == core.OrgPaused && org.Reason == core.ReasonSponsorInactive {
		return
	}
	if s.setState(org, core.OrgPaused, core.ReasonSponsorInactive) {
		s.log.Warn("an organization is paused: the sponsor of the bridge's seat has not signed in; it will ask again", "tenant", org.Tenant, "slug", org.TenantSlug, "team", org.TeamID, "sponsor", org.CreatedBy, "cause", cause)
	}
}

// markRecovered records that the directory accepts the bridge's seat again.
func (s *Supervisor) markRecovered(org core.Org) {
	if s.setState(org, core.OrgConnected, "") {
		s.log.Info("an organization is connected again: the directory accepts the bridge's seat", "tenant", org.Tenant, "slug", org.TenantSlug)
	}
}

// markBridgeRemoved records that the bridge's seat is gone (its sponsor was
// removed). Only Reconnect brings it back, so the worker does not ask again.
func (s *Supervisor) markBridgeRemoved(org core.Org, cause error) {
	if s.setState(org, core.OrgDisconnected, core.ReasonBridgeRemoved) {
		s.log.Warn("an organization's bridge seat was removed; the organization is disconnected until an admin reconnects", "tenant", org.Tenant, "slug", org.TenantSlug, "team", org.TeamID, "cause", cause)
	}
}

// stop ends one organization's bridge and waits for it, up to
// StopTimeout, in a goroutine of its own, so a bridge that is slow to stop
// never holds back another organization (SPEC-0002 §10). It answers a
// channel that closes when the bridge has stopped, or after StopTimeout;
// nil when there was no bridge.
func (s *Supervisor) stop(tenant string) <-chan struct{} {
	s.mu.Lock()
	e := s.entries[tenant]
	delete(s.entries, tenant)
	s.mu.Unlock()
	if e == nil {
		return nil
	}
	e.cancel()
	stopped := make(chan struct{})
	s.stopping.Add(1)
	go func() {
		defer s.stopping.Done()
		defer close(stopped)
		select {
		case <-e.done:
		case <-time.After(s.cfg.StopTimeout):
			s.log.Warn("an organization's bridge did not stop in time", "tenant", tenant)
		}
	}()
	return stopped
}

// stopAll stops every bridge and waits for every stop, each up to
// StopTimeout, together.
func (s *Supervisor) stopAll() {
	s.mu.Lock()
	tenants := make([]string, 0, len(s.entries))
	for t := range s.entries {
		tenants = append(tenants, t)
	}
	s.mu.Unlock()
	for _, t := range tenants {
		s.stop(t)
	}
	s.stopping.Wait()
}
