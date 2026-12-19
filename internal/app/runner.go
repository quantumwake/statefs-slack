// Package app joins the bridge's parts into a running process: the link
// checks at start and every few minutes, the loops of each link, the
// probes, the metrics and the stop order (docs/SPEC.md §3, §4.1, §4.8).
// cmd/statefs-slack builds the adapters and the use cases and hands them
// here; this package builds none of them.
//
// It imports internal/core and the standard library, and nothing else.
// The parts it needs are small interfaces declared here, which the core
// use cases satisfy.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Checker checks a link (core.Links).
type Checker interface {
	Check(ctx context.Context, l core.Link) (core.Link, error)
}

// Outbound pumps a link's conversation to Slack (core.Outbound).
type Outbound interface {
	Pump(ctx context.Context, l core.Link) (int, error)
}

// Inbound takes Slack messages into a link's conversation (core.Inbound).
type Inbound interface {
	Attach(l core.Link)
	Detach(channel string)
	Wake(l core.Link) <-chan struct{}
	CatchUpWake(l core.Link) <-chan struct{}
	Drain(ctx context.Context, l core.Link) (int, error)
	CatchUp(ctx context.Context, l core.Link) (int, error)
	EndWindows(ctx context.Context, l core.Link) error
	Hide(ctx context.Context, l core.Link, publicUntil time.Time) error
	Resume(ctx context.Context, l core.Link) (bool, error)
}

// Waiter is the doorbell of the conversations (core.Conversations).
type Waiter interface {
	Wait(ctx context.Context, id string, from int64, d time.Duration) error
}

// Cursors tells where a link's out loop is (core.State).
type Cursors interface {
	OutCursor(l core.Link) (int64, bool)
}

// Listener is the Socket Mode listener (adapter/slack).
type Listener interface {
	Run(ctx context.Context) error
	Connected() bool
}

// Parts are the parts that Runner joins.
type Parts struct {
	Checker  Checker
	Out      Outbound
	In       Inbound
	Waiter   Waiter
	Cursors  Cursors
	Listener Listener
	Metrics  *Metrics
	Clock    core.Clock
	Log      *slog.Logger
}

// Config configures Runner.
type Config struct {
	Links []core.Link
	// Recheck is how often the links are checked again (5 minutes).
	Recheck time.Duration
	// CatchUp is how often history is read again (5 minutes).
	CatchUp time.Duration
	// WaitFor is how long one wait on the doorbell lasts.
	WaitFor time.Duration
	// ShutdownTimeout bounds the stop of the HTTP server.
	ShutdownTimeout time.Duration
	// CheckErrors is how many checks in a row may fail without a refusal
	// before a running link stops (default 3).
	CheckErrors int
	// CheckErrorsFor is how long checks must keep failing, from the
	// first error of the run, before a running link stops (default
	// Recheck). Both bounds must be passed: a short outage of the
	// directory or of Slack (a restart, a 429, a 5xx) does not stop a
	// healthy link, whose queue and delete events would be lost.
	CheckErrorsFor time.Duration
	// OnLinkState, when set, is told how a link stands each time it
	// changes: reason "" when the link runs, else the word of its refusal
	// (core.Reason). The gateway's worker stores it. It is called from the
	// link's own goroutine and must not block for long.
	OnLinkState func(l core.Link, reason string)
	// StopOnRevoked, when set, makes Work and Run stop with an error that
	// wraps core.ErrAuthRevoked when a link check finds that Slack no
	// longer accepts the bot token, or core.ErrSponsorInactive or
	// core.ErrBridgeRemoved when the directory refuses the bridge's seat.
	// The gateway's worker sets it, so that it can mark the organization
	// disconnected or paused; v1 leaves it off and keeps retrying.
	StopOnRevoked bool
}

// Runner runs the bridge: one manager per link, the listener, the probes
// and the metrics.
type Runner struct {
	cfg   Config
	parts Parts

	running atomic.Int64
	mu      sync.Mutex
	state   map[string]string    // conversation → last refusal reason, "" when it runs
	hiding  map[string]time.Time // link key → refused as private or shared; Hide not yet in the journal
	revoked chan error           // a check found the tokens revoked (StopOnRevoked)
	failed  chan error           // a goroutine of the bridge panicked (guard)
}

// NewRunner builds a Runner.
func NewRunner(cfg Config, parts Parts) *Runner {
	if cfg.WaitFor <= 0 {
		cfg.WaitFor = 30 * time.Second
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = 10 * time.Second
	}
	if cfg.CheckErrors <= 0 {
		cfg.CheckErrors = 3
	}
	if cfg.CheckErrorsFor <= 0 {
		cfg.CheckErrorsFor = cfg.Recheck
	}
	if parts.Log == nil {
		parts.Log = slog.Default()
	}
	return &Runner{cfg: cfg, parts: parts, state: map[string]string{}, hiding: map[string]time.Time{}, revoked: make(chan error, 1), failed: make(chan error, 1)}
}

// ErrNoLinkRuns is why /readyz says not ready: no link passed its check.
var ErrNoLinkRuns = errors.New("no link runs: every link is refused or not yet checked")

// Ready answers nil when at least one link runs (SPEC §4.1).
func (r *Runner) Ready() error {
	if r.running.Load() == 0 {
		return ErrNoLinkRuns
	}
	return nil
}

// Running answers how many links run.
func (r *Runner) Running() int { return int(r.running.Load()) }

func (r *Runner) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := r.Ready(); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(err.Error() + "\n"))
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, req *http.Request) {
		r.refreshGauges()
		r.parts.Metrics.Handler().ServeHTTP(w, req)
	})
	return mux
}

// Run serves /healthz, /readyz and /metrics on ln, and runs the links and
// the listener until ctx ends or the server or the listener fails. It
// stops in this order: the listener (no new events), the links (each loop
// finishes the message it is on), and last the HTTP server, so that the
// probes and the metrics answer to the end. It answers nil after a clean
// stop.
func (r *Runner) Run(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: r.routes(), ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	cause, serverDone := r.work(ctx, served)

	var shutdownErr error
	if !serverDone {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.cfg.ShutdownTimeout)
		defer cancel()
		shutdownErr = srv.Shutdown(stop)
		<-served
	}
	return errors.Join(cause, shutdownErr)
}

// Work runs the links and the listener, with no HTTP server of its own,
// until ctx ends, the listener fails, or a goroutine of the bridge panics. It stops the listener first and
// then the links. The gateway's worker runs one Runner's Work for each
// organization and serves one set of probes for all of them. It answers
// nil after a clean stop.
func (r *Runner) Work(ctx context.Context) error {
	cause, _ := r.work(ctx, nil)
	return cause
}

// work is the part of Run that Work shares: the listener and the links.
// served, when not nil, is the HTTP server's result, which also ends the
// run. It answers the cause of the stop and whether it was the server.
func (r *Runner) work(ctx context.Context, served <-chan error) (cause error, serverDone bool) {
	listenCtx, stopListen := context.WithCancel(context.WithoutCancel(ctx))
	defer stopListen()
	listened := make(chan error, 1)
	go func() {
		var err error
		if panicked := r.guard("the listener", func() { err = r.parts.Listener.Run(listenCtx) }); panicked != nil {
			err = panicked
		}
		listened <- err
	}()

	linksCtx, stopLinks := context.WithCancel(context.WithoutCancel(ctx))
	defer stopLinks()
	var links sync.WaitGroup
	for _, l := range r.cfg.Links {
		links.Go(func() { _ = r.guard("the link "+l.Conversation, func() { r.manage(linksCtx, l) }) })
	}

	select {
	case <-ctx.Done():
	case err := <-listened:
		cause = fmt.Errorf("listener stopped: %w", err)
		listened <- err
	case err := <-served:
		serverDone = true
		cause = fmt.Errorf("serve: %w", err)
	case err := <-r.revoked:
		cause = err
	case err := <-r.failed:
		cause = err
	}

	stopListen()
	<-listened
	stopLinks()
	links.Wait()
	return cause, serverDone
}

// refreshGauges sets the gauges to the state of now, at each scrape.
func (r *Runner) refreshGauges() {
	r.parts.Metrics.setGauge("statefs_slack_links_running", float64(r.running.Load()))
	connected := 0.0
	if r.parts.Listener.Connected() {
		connected = 1
	}
	r.parts.Metrics.setGauge("statefs_slack_socket_connected", connected)
}

// linkRun is the loops of one running link.
type linkRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (lr *linkRun) stop() {
	lr.cancel()
	<-lr.done
}

// start runs the link's loops under a context of its own.
func (r *Runner) start(ctx context.Context, l core.Link) *linkRun {
	lctx, cancel := context.WithCancel(ctx)
	lr := &linkRun{cancel: cancel, done: make(chan struct{})}
	r.running.Add(1)
	go func() {
		defer close(lr.done)
		_ = r.guard("the loops of the link "+l.Conversation, func() { r.runLink(lctx, l) })
	}()
	return lr
}

// manage checks one link now and every Recheck, and starts or stops its
// loops by the answer (SPEC §4.1). A refused link is logged once for each
// reason, counted, and checked again; it does not stop the others.
//
// A check that fails without a refusal (Reason "error": the directory or
// Slack did not answer) says nothing about the link, and is tried again
// soon, with a back-off from 1 second up to Recheck. A running link keeps
// running through such errors, and stops after CheckErrors of them in a
// row: a sign-in that keeps failing must not leave it running for ever.
// A refused link stops before the refusal is recorded.
func (r *Runner) manage(ctx context.Context, l core.Link) {
	var run *linkRun
	stop := func() {
		run.stop()
		run = nil
		r.running.Add(-1)
	}
	defer func() {
		if run != nil {
			run.stop()
		}
	}()

	var soon core.Backoff
	var lastPass time.Time // when the last check that passed began
	errs := 0              // checks in a row that failed without a refusal
	var firstErr time.Time // when the first of those checks began
	for {
		began := r.parts.Clock.Now()
		checked, err := r.parts.Checker.Check(ctx, l)
		if ctx.Err() != nil {
			return
		}
		wait := r.cfg.Recheck
		switch {
		case err == nil:
			soon.Reset()
			errs = 0
			lastPass = began
			if run == nil {
				r.setState(l, "")
				run = r.start(ctx, checked)
				r.parts.Log.Info("link runs", "conversation", l.Conversation, "channel", l.Channel)
			}
		case r.cfg.StopOnRevoked && (errors.Is(err, core.ErrAuthRevoked) || errors.Is(err, core.ErrSponsorInactive) || errors.Is(err, core.ErrBridgeRemoved)):
			select {
			case r.revoked <- fmt.Errorf("link %s: %w", l.Conversation, err):
			default: // another link said it first
			}
			return
		case core.Reason(err) == "error":
			wait = min(soon.Next(), r.cfg.Recheck)
			if errs == 0 {
				firstErr = began
			}
			errs++
			failingFor := began.Sub(firstErr)
			if run != nil && (errs < r.cfg.CheckErrors || failingFor < r.cfg.CheckErrorsFor) {
				r.parts.Log.Warn("link check failed; the link keeps running", "conversation", l.Conversation, "channel", l.Channel, "err", err, "in_a_row", errs, "failing_for", failingFor, "again_in", wait)
				break
			}
			if run != nil {
				stop()
				r.parts.Log.Warn("link stopped: its checks failed", "conversation", l.Conversation, "channel", l.Channel, "in_a_row", errs, "failing_for", failingFor)
			}
			r.refused(ctx, l, err, lastPass)
		default:
			soon.Reset()
			errs = 0
			if run != nil {
				stop()
			}
			r.refused(ctx, l, err, lastPass)
		}
		if err := r.parts.Clock.Sleep(ctx, wait); err != nil {
			return
		}
	}
}

// refused counts a refusal, and logs it once for each reason. A refusal
// for a private or shared channel hides the link: when it runs again,
// what was written while it was refused is skipped (SPEC §4.1).
func (r *Runner) refused(ctx context.Context, l core.Link, err error, publicUntil time.Time) {
	reason := core.Reason(err)
	r.parts.Metrics.Refused(reason)
	r.mu.Lock()
	prev, seen := r.state[l.Conversation]
	same := seen && prev == reason
	r.mu.Unlock()
	if !same {
		r.parts.Log.Warn("link refused", "conversation", l.Conversation, "channel", l.Channel, "reason", reason, "err", err)
		r.setState(l, reason)
	}
	if reason == "private" || reason == "shared" {
		r.hide(ctx, l, publicUntil)
	}
}

// hide records in the journal that the link is hidden. When the journal
// fails, the link is kept in hiding, and runLink writes it before the
// link runs again.
func (r *Runner) hide(ctx context.Context, l core.Link, publicUntil time.Time) {
	r.mu.Lock()
	if t, ok := r.hiding[l.Key()]; ok {
		publicUntil = t // the first refusal's time
	}
	r.mu.Unlock()
	err := r.parts.In.Hide(ctx, l, publicUntil)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.hiding[l.Key()] = publicUntil
		r.parts.Log.Warn("could not record the refusal; will try again", "conversation", l.Conversation, "err", err)
		return
	}
	delete(r.hiding, l.Key())
}

// stillHiding answers the time of a refusal that Hide has not yet
// recorded.
func (r *Runner) stillHiding(l core.Link) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.hiding[l.Key()]
	return t, ok
}

func (r *Runner) setState(l core.Link, reason string) {
	r.mu.Lock()
	r.state[l.Conversation] = reason
	r.mu.Unlock()
	if r.cfg.OnLinkState != nil {
		r.cfg.OnLinkState(l, reason)
	}
}

// runLink runs the loops of one checked link until ctx ends: out, the in
// queue, and catch-up, each on its own so that one that waits holds back
// no other. A link that was refused as private or shared first carries
// what was written while the channel was public, and skips the rest
// (core.Inbound.Resume).
func (r *Runner) runLink(ctx context.Context, l core.Link) {
	r.parts.In.Attach(l)
	defer r.parts.In.Detach(l.Channel)
	if publicUntil, ok := r.stillHiding(l); ok {
		r.retry(ctx, l, "record the refusal", func() error { return r.parts.In.Hide(ctx, l, publicUntil) })
		if ctx.Err() != nil {
			return // stopped before the journal took it: still in hiding
		}
		r.mu.Lock()
		delete(r.hiding, l.Key())
		r.mu.Unlock()
	}
	var skipped bool
	r.retry(ctx, l, "resume", func() (err error) { skipped, err = r.parts.In.Resume(ctx, l); return err })
	if ctx.Err() != nil {
		return
	}
	if skipped {
		r.parts.Log.Info("the channel was not public: what was written while the link was refused is not carried", "conversation", l.Conversation, "channel", l.Channel)
	}

	var wg sync.WaitGroup
	wg.Go(func() { _ = r.guard("the out loop of the link "+l.Conversation, func() { r.outLoop(ctx, l) }) })
	wg.Go(func() { _ = r.guard("the in loop of the link "+l.Conversation, func() { r.inLoop(ctx, l) }) })
	wg.Go(func() { _ = r.guard("the catch-up loop of the link "+l.Conversation, func() { r.catchUpLoop(ctx, l) }) })
	wg.Go(func() { _ = r.guard("the approvals loop of the link "+l.Conversation, func() { r.windowLoop(ctx, l) }) })
	wg.Wait()
}

// guard runs f in the calling goroutine and turns a panic in it into the
// bridge's error: the panic is logged with its stack, Work and Run stop
// with it, and the caller of Work (the gateway's Supervisor, which retries
// one organization's bridge and keeps the others running) or of Run (v1's
// process, which exits with it) handles it as any other failure. Every
// goroutine of the Runner runs under guard, so that a bug in one
// organization's bridge cannot end the gateway's worker. It answers the
// error of a panic, or nil.
func (r *Runner) guard(what string, f func()) (panicked error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		panicked = fmt.Errorf("%s panicked: %v", what, p)
		r.parts.Log.Error("a goroutine of the bridge panicked; the bridge stops", "what", what, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		select {
		case r.failed <- panicked:
		default: // another goroutine said it first
		}
	}()
	f()
	return nil
}

// retry calls f until it works or ctx ends, backing off from 1 second to
// 5 minutes between failures.
func (r *Runner) retry(ctx context.Context, l core.Link, what string, f func() error) {
	var b core.Backoff
	for ctx.Err() == nil {
		err := f()
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		d := b.Next()
		r.parts.Log.Warn("will try again", "what", what, "conversation", l.Conversation, "err", err, "in", d)
		if r.parts.Clock.Sleep(ctx, d) != nil {
			return
		}
	}
}

// outLoop reads the conversation and posts to Slack: a pass until there
// is nothing more, then a wait on the doorbell (SPEC §4.2).
func (r *Runner) outLoop(ctx context.Context, l core.Link) {
	for ctx.Err() == nil {
		r.retry(ctx, l, "out", func() error {
			for {
				n, err := r.parts.Out.Pump(ctx, l)
				if err != nil || n == 0 {
					return err
				}
			}
		})
		from, _ := r.parts.Cursors.OutCursor(l)
		// A wait that fails still returns to the loop: the next pass reads.
		if err := r.parts.Waiter.Wait(ctx, l.ConversationID, from, r.cfg.WaitFor); err != nil && ctx.Err() == nil {
			_ = r.parts.Clock.Sleep(ctx, time.Second)
		}
	}
}

// inLoop drains the queue when the listener put a message on it (SPEC
// §4.3). It never waits for catch-up.
func (r *Runner) inLoop(ctx context.Context, l core.Link) {
	wake := r.parts.In.Wake(l)
	for {
		r.retry(ctx, l, "in", func() error { _, err := r.parts.In.Drain(ctx, l); return err })
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

// windowLoop takes the button Revoke away when an approval ended (SPEC-0010).
// What fails is done on the next tick: a click on a button that stayed too
// long does not count.
func (r *Runner) windowLoop(ctx context.Context, l core.Link) {
	tick := time.NewTicker(r.cfg.WaitFor)
	defer tick.Stop()
	for {
		if err := r.parts.In.EndWindows(ctx, l); err != nil && ctx.Err() == nil {
			r.parts.Log.Warn("a message with the button Revoke could not be updated", "conversation", l.Conversation, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// catchUpLoop catches up from history at start, every CatchUp, and at
// once when the queue was full (SPEC §4.3).
func (r *Runner) catchUpLoop(ctx context.Context, l core.Link) {
	tick := time.NewTicker(r.cfg.CatchUp)
	defer tick.Stop()
	now := r.parts.In.CatchUpWake(l)
	for {
		r.retry(ctx, l, "catch-up", func() error { _, err := r.parts.In.CatchUp(ctx, l); return err })
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-now:
		}
	}
}
