package app

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// These tests are the regression tests of the PR #9 review: a panic in
// one organization's runner, a link removed and added again, and the
// race of markDisconnected.

// panicListener is a Socket Mode listener with a bug: Run panics.
type panicListener struct{}

func (panicListener) Run(context.Context) error { panic("the listener of this organization is broken") }
func (panicListener) Connected() bool           { return false }

// panicChecker is a link check with a bug.
type panicChecker struct{}

func (panicChecker) Check(context.Context, core.Link) (core.Link, error) {
	panic("the link check of this organization is broken")
}

// panicOut is an out loop with a bug: Pump panics.
type panicOut struct{}

func (panicOut) Pump(context.Context, core.Link) (int, error) {
	panic("the out loop of this organization is broken")
}

// runnerFactory builds a real Runner on core fakes for each organization.
// break_ changes the parts of the organization "bad".
type runnerFactory struct {
	t      *testing.T
	break_ func(w *world)

	mu     sync.Mutex
	worlds map[string][]*world
}

func (f *runnerFactory) Build(_ context.Context, spec OrgSpec) (Instance, error) {
	w := newWorld(f.t, spec.Links...)
	w.runner.cfg.OnLinkState = spec.Report
	w.runner.cfg.StopOnRevoked = true
	if spec.Org.Tenant == "bad" {
		f.break_(w)
	}
	f.mu.Lock()
	f.worlds[spec.Org.Tenant] = append(f.worlds[spec.Org.Tenant], w)
	f.mu.Unlock()
	return w.runner, nil
}

func (f *runnerFactory) built(tenant string) []*world {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*world(nil), f.worlds[tenant]...)
}

// A panic in any goroutine of one organization's Runner (the listener, a
// link's check, a link's loops) ends that organization's bridge with an
// error: the Supervisor retries it, the other organization keeps
// mirroring, and the process lives.
func TestAPanicInOneOrgsRunnerEndsThatBridgeOnly(t *testing.T) {
	for name, break_ := range map[string]func(w *world){
		"listener":   func(w *world) { w.runner.parts.Listener = panicListener{} },
		"link check": func(w *world) { w.runner.parts.Checker = panicChecker{} },
		"out loop":   func(w *world) { w.runner.parts.Out = panicOut{} },
	} {
		t.Run(name, func(t *testing.T) {
			f := &runnerFactory{t: t, break_: break_, worlds: map[string][]*world{}}
			w := newSupWorld(t, SupervisorConfig{RetryMin: 20 * time.Millisecond, RetryMax: 40 * time.Millisecond, Resync: 30 * time.Millisecond}, nil)
			w.sup.factory = f
			w.connect(t, "good", "TG")
			w.link(t, "good", "one", "C1")
			w.connect(t, "bad", "TB")
			w.link(t, "bad", "one", "C1")
			w.run(t)

			eventually(t, "bad to panic and be started again", func() bool {
				return len(f.built("bad")) >= 2 && strings.Contains(w.logged(), "panic")
			})
			good := f.built("good")
			if len(good) != 1 {
				t.Fatalf("good was built %d times: bad's panic touched it", len(good))
			}
			g := good[0]
			eventually(t, "good's link", func() bool { return g.runner.Running() == 1 })
			id, _ := g.conv.Resolve(context.Background(), "one")
			g.conv.Seed(id, core.Post{EventID: "E1", Kind: "post.report", Participant: "arch", Text: "after bad's panic", Position: -1})
			eventually(t, "good to mirror after bad's panic", func() bool { return len(g.slack.Sent()) == 1 })
		})
	}
}

// A link removed and added again (the same conversation, channel and
// kinds) before the Supervisor looked again is stored as pending, but the
// bridge, which never changed, already said how it stands and will not say
// it again. The Supervisor writes its last word onto the pending link.
func TestALinkAddedAgainGetsTheBridgesWord(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{Resync: time.Hour}, func(o core.Orgs) core.Orgs { return silent{o} })
	w.connect(t, "a", "TA")
	w.link(t, "a", "talk", "C1")
	w.run(t)
	eventually(t, "a", func() bool { return w.sup.Running() == 1 })
	spec := w.factory.last("a").spec
	spec.Report(spec.Links[0], "")
	state := func() core.LinkRecord {
		links, _ := w.orgs.Links(context.Background(), "a")
		if len(links) != 1 {
			return core.LinkRecord{}
		}
		return links[0]
	}
	if got := state(); got.State != core.LinkRunning {
		t.Fatalf("after the report: %+v", got)
	}

	// Removed and added again before any reconcile: the store says pending.
	_ = w.orgs.DeleteLink(context.Background(), "a", "talk")
	w.link(t, "a", "talk", "C1")
	if got := state(); got.State != core.LinkPending {
		t.Fatalf("the link added again is %q, want pending", got.State)
	}
	w.sup.reconcile(context.Background(), "a")
	if got := state(); got.State != core.LinkRunning {
		t.Fatalf("after the reconcile the link is %q, want running (the bridge's word)", got.State)
	}
	if w.factory.count("a") != 1 {
		t.Fatal("the bridge was restarted for a link that did not change")
	}

	// A refusal is written back the same way, with its reason.
	spec.Report(spec.Links[0], "not_member")
	_ = w.orgs.DeleteLink(context.Background(), "a", "talk")
	w.link(t, "a", "talk", "C1")
	w.sup.reconcile(context.Background(), "a")
	if got := state(); got.State != core.LinkRefused || got.Reason != "not_member" {
		t.Fatalf("after the reconcile: %+v, want refused not_member", got)
	}
}

// racingOrgs lets an admin connect again (new tokens) at the worst moment
// of markDisconnected: just after a read of the record, or just before
// its write, whichever comes first.
type racingOrgs struct {
	core.Orgs
	once   sync.Once
	tenant string
	put    func()
}

func (r *racingOrgs) Get(ctx context.Context, tenant string) (core.Org, error) {
	o, err := r.Orgs.Get(ctx, tenant)
	if tenant == r.tenant {
		r.once.Do(r.put)
	}
	return o, err
}

func (r *racingOrgs) SetStateIf(ctx context.Context, tenant string, bot, app, identity []byte, state, reason string) error {
	if tenant == r.tenant {
		r.once.Do(r.put)
	}
	return r.Orgs.SetStateIf(ctx, tenant, bot, app, identity, state, reason)
}

// An admin who connects again while an old bridge's revocation is being
// recorded is never disconnected by it, whatever the order of the two
// writes.
func TestMarkDisconnectedNeverDisconnectsANewConnection(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	old := w.connect(t, "a", "TA")
	race := &racingOrgs{Orgs: w.orgs, tenant: "a"}
	race.put = func() {
		cur, _ := w.orgs.Get(context.Background(), "a")
		cur.SealedBotToken, _ = w.sealer.Seal("a", core.FieldBotToken, []byte("xoxb-new"))
		_ = w.orgs.Put(context.Background(), cur)
	}
	w.sup.orgs = race
	w.sup.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	w.sup.markDisconnected(old, core.ErrAuthRevoked)
	if o, _ := w.orgs.Get(context.Background(), "a"); o.State != core.OrgConnected {
		t.Fatalf("the old bridge's revocation disconnected the new connection: %+v", o.State)
	}
}

// A pending link the bridge has not reported yet is left for the bridge;
// a store that fails while the word is written back is logged.
func TestRestorePendingLeavesUnreportedLinksAndLogsFailures(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{Resync: time.Hour}, func(o core.Orgs) core.Orgs { return silent{o} })
	w.connect(t, "a", "TA")
	w.link(t, "a", "talk", "C1")
	w.link(t, "a", "other", "C2")
	w.run(t)
	eventually(t, "a", func() bool { return w.sup.Running() == 1 })
	spec := w.factory.last("a").spec
	spec.Report(spec.Links[1], "") // talk (the links are ordered by conversation)
	_ = w.orgs.DeleteLink(context.Background(), "a", "talk")
	w.link(t, "a", "talk", "C1")
	links, _ := w.orgs.Links(context.Background(), "a")
	w.orgs.SetErr(errAt("down"))
	w.sup.restorePending(context.Background(), "a", links)
	w.orgs.SetErr(nil)
	if !strings.Contains(w.logged(), "could not store a link's state") {
		t.Fatalf("the failure was not logged:\n%s", w.logged())
	}
	w.sup.restorePending(context.Background(), "a", links)
	got, _ := w.orgs.Links(context.Background(), "a")
	for _, l := range got {
		want := core.LinkPending
		if l.Conversation == "talk" {
			want = core.LinkRunning
		}
		if l.State != want {
			t.Fatalf("%s is %q, want %q", l.Conversation, l.State, want)
		}
	}
}

type errAt string

func (e errAt) Error() string { return string(e) }
