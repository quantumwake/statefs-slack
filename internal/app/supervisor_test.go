package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// fakeBridge is one organization's bridge for the Supervisor tests.
type fakeBridge struct {
	spec    OrgSpec
	stopped chan struct{}
	exit    chan error // an error here ends Work
	ignore  bool       // Work does not return when its context ends
}

func (b *fakeBridge) Work(ctx context.Context) error {
	defer close(b.stopped)
	if b.ignore {
		<-time.After(300 * time.Millisecond)
		return nil
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-b.exit:
		return err
	}
}

// fakeFactory builds fakeBridges and remembers them.
type fakeFactory struct {
	mu       sync.Mutex
	built    map[string][]*fakeBridge // tenant → every bridge built
	tries    map[string]int           // tenant → every call of Build, failed or not
	buildErr map[string]error
	panicFor string
	ignore   bool
	slow     chan struct{} // when set, Build waits for it to close
}

func newFactory() *fakeFactory {
	return &fakeFactory{built: map[string][]*fakeBridge{}, tries: map[string]int{}, buildErr: map[string]error{}}
}

func (f *fakeFactory) Build(ctx context.Context, spec OrgSpec) (Instance, error) {
	f.mu.Lock()
	f.tries[spec.Org.Tenant]++
	f.mu.Unlock()
	if f.slow != nil && spec.Org.Tenant == "slow" {
		select {
		case <-f.slow:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if spec.Org.Tenant == f.panicFor {
		panic("this organization's bridge is broken")
	}
	if err := f.buildErr[spec.Org.Tenant]; err != nil {
		return nil, err
	}
	b := &fakeBridge{spec: spec, stopped: make(chan struct{}), exit: make(chan error, 1), ignore: f.ignore}
	f.built[spec.Org.Tenant] = append(f.built[spec.Org.Tenant], b)
	return b, nil
}

func (f *fakeFactory) attempts(tenant string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tries[tenant]
}

func (f *fakeFactory) count(tenant string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.built[tenant])
}

func (f *fakeFactory) last(tenant string) *fakeBridge {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.built[tenant]); n > 0 {
		return f.built[tenant][n-1]
	}
	return nil
}

func (f *fakeFactory) fail(tenant string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buildErr[tenant] = err
}

// silent hides the Watch of a store: the Supervisor must find changes by
// its resync.
type silent struct{ core.Orgs }

func (silent) Watch(ctx context.Context) (<-chan string, error) {
	ch := make(chan string)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

type supWorld struct {
	orgs    *core.FakeOrgs
	sealer  *core.FakeSealer
	factory *fakeFactory
	sup     *Supervisor
	cancel  context.CancelFunc
	done    chan error
	logs    *strings.Builder
	mu      sync.Mutex
}

func (w *supWorld) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.logs.Write(p)
	return len(p), nil
}

func (w *supWorld) logged() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.logs.String()
}

func newSupWorld(t *testing.T, cfg SupervisorConfig, wrap func(core.Orgs) core.Orgs) *supWorld {
	t.Helper()
	w := &supWorld{orgs: core.NewFakeOrgs(), sealer: core.NewFakeSealer("k1"), factory: newFactory(), logs: &strings.Builder{}}
	if cfg.StopTimeout == 0 {
		cfg.StopTimeout = 2 * time.Second
	}
	var orgs core.Orgs = w.orgs
	if wrap != nil {
		orgs = wrap(orgs)
	}
	w.sup = NewSupervisor(cfg, orgs, w.sealer, w.factory, core.SystemClock{}, slog.New(slog.NewTextHandler(w, nil)))
	return w
}

func (w *supWorld) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.done = make(chan error, 1)
	go func() { w.done <- w.sup.Run(ctx) }()
	t.Cleanup(func() { w.stop(t) })
	eventually(t, "the supervisor to watch", func() bool { return w.sup.Ready() == nil })
}

func (w *supWorld) stop(t *testing.T) error {
	t.Helper()
	if w.cancel == nil {
		return nil
	}
	w.cancel()
	w.cancel = nil
	select {
	case err := <-w.done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor did not stop")
	}
	return nil
}

// connect stores a connected organization with sealed secrets.
func (w *supWorld) connect(t *testing.T, tenant, team string) core.Org {
	t.Helper()
	seal := func(field, s string) []byte { b, _ := w.sealer.Seal(tenant, field, []byte(s)); return b }
	o := core.Org{
		Tenant: tenant, TenantSlug: tenant + "-slug", TeamID: team, TeamName: team, BotUserID: "U",
		SealedBotToken: seal(core.FieldBotToken, "xoxb-"+tenant), SealedAppToken: seal(core.FieldAppToken, "xapp-"+tenant), SealedIdentity: seal(core.FieldIdentity, "id-"+tenant),
		State: core.OrgConnected, CreatedBy: "dana",
	}
	if err := w.orgs.Put(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	return o
}

func (w *supWorld) link(t *testing.T, tenant, conv, channel string) {
	t.Helper()
	if err := w.orgs.PutLink(context.Background(), core.LinkRecord{Tenant: tenant, Conversation: conv, Channel: channel, CreatedBy: "dana"}); err != nil {
		t.Fatal(err)
	}
}

func TestSupervisorRunsOneBridgePerConnectedOrg(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.connect(t, "a", "TA")
	w.link(t, "a", "talk", "C1")
	w.connect(t, "b", "TB")
	off := w.connect(t, "off", "TO")
	_ = w.orgs.SetStateIf(context.Background(), off.Tenant, off.SealedBotToken, off.SealedAppToken, off.SealedIdentity, core.OrgDisconnected, "revoked")
	w.run(t)

	eventually(t, "two bridges", func() bool { return w.sup.Running() == 2 })
	if w.factory.count("off") != 0 {
		t.Fatal("a disconnected organization has a bridge")
	}
	spec := w.factory.last("a").spec
	if spec.BotToken != "xoxb-a" || spec.AppToken != "xapp-a" || string(spec.Identity) != "id-a" ||
		len(spec.Links) != 1 || spec.Links[0].Conversation != "talk" || spec.Links[0].Channel != "C1" || spec.Org.TenantSlug != "a-slug" {
		t.Fatalf("the spec of a: %+v", spec)
	}
	if got := w.factory.last("b").spec.BotToken; got != "xoxb-b" {
		t.Fatalf("b was given %q: the organizations are mixed up", got)
	}
	if strings.Contains(w.logged(), "xoxb-") || strings.Contains(w.logged(), "xapp-") || strings.Contains(w.logged(), "id-a") {
		t.Fatalf("a secret is in the log:\n%s", w.logged())
	}
}

func TestSupervisorStartsAndStopsLive(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.run(t)
	if w.sup.Running() != 0 {
		t.Fatal("a bridge runs with no organization")
	}
	w.connect(t, "a", "TA")
	eventually(t, "a to start", func() bool { return w.sup.Running() == 1 })
	first := w.factory.last("a")

	// A link changes the bridge: it restarts with the link.
	w.link(t, "a", "talk", "C1")
	eventually(t, "a to restart", func() bool { return w.factory.count("a") == 2 })
	<-first.stopped
	eventually(t, "the second bridge to run", func() bool { return w.sup.Running() == 1 })
	if links := w.factory.last("a").spec.Links; len(links) != 1 {
		t.Fatalf("the restarted bridge has links %+v", links)
	}

	// A change of a link's state is the bridge's own word: no restart.
	_ = w.orgs.SetLinkState(context.Background(), "a", "talk", core.LinkRunning, "")
	time.Sleep(200 * time.Millisecond)
	if w.factory.count("a") != 2 {
		t.Fatal("a link's state made the bridge restart")
	}

	// New tokens restart it.
	cur, _ := w.orgs.Get(context.Background(), "a")
	cur.SealedBotToken, _ = w.sealer.Seal("a", core.FieldBotToken, []byte("xoxb-a2"))
	_ = w.orgs.Put(context.Background(), cur)
	eventually(t, "a to restart with new tokens", func() bool { return w.factory.count("a") == 3 })

	// Removing the link restarts it again, with none.
	_ = w.orgs.DeleteLink(context.Background(), "a", "talk")
	eventually(t, "a to restart without the link", func() bool {
		b := w.factory.last("a")
		return w.factory.count("a") == 4 && len(b.spec.Links) == 0
	})

	// Disconnect stops it for good.
	b := w.factory.last("a")
	_ = w.orgs.Delete(context.Background(), "a")
	select {
	case <-b.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the bridge did not stop when the organization was deleted")
	}
	eventually(t, "no bridge", func() bool { return w.sup.Running() == 0 })
}

func TestSupervisorStopsAnOrgThatIsDisconnected(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.connect(t, "a", "TA")
	w.connect(t, "b", "TB")
	w.run(t)
	eventually(t, "two", func() bool { return w.sup.Running() == 2 })
	a := w.factory.last("a")
	oa, _ := w.orgs.Get(context.Background(), "a")
	_ = w.orgs.SetStateIf(context.Background(), "a", oa.SealedBotToken, oa.SealedAppToken, oa.SealedIdentity, core.OrgDisconnected, "x")
	<-a.stopped
	eventually(t, "one", func() bool { return w.sup.Running() == 1 })
	b := w.factory.last("b")
	select {
	case <-b.stopped:
		t.Fatal("b stopped with a")
	default:
	}
}

func TestOneOrgsFailureNeverTouchesAnother(t *testing.T) {
	t.Run("an error", func(t *testing.T) {
		w := newSupWorld(t, SupervisorConfig{RetryMin: 20 * time.Millisecond, RetryMax: 40 * time.Millisecond, Resync: 30 * time.Millisecond}, nil)
		w.connect(t, "good", "TG")
		w.connect(t, "bad", "TB")
		w.factory.fail("bad", errors.New("statefs is down for bad"))
		w.run(t)
		eventually(t, "good to run", func() bool { return w.sup.Running() == 1 })
		eventually(t, "bad to be tried again", func() bool { return strings.Count(w.logged(), "statefs is down for bad") >= 2 })
		if w.factory.count("good") != 1 {
			t.Fatalf("good was built %d times", w.factory.count("good"))
		}
		// bad gets well and runs.
		w.factory.fail("bad", nil)
		eventually(t, "bad to run", func() bool { return w.sup.Running() == 2 })
	})
	t.Run("a panic", func(t *testing.T) {
		w := newSupWorld(t, SupervisorConfig{RetryMin: time.Hour}, nil)
		w.factory.panicFor = "bad"
		w.connect(t, "bad", "TB")
		w.connect(t, "good", "TG")
		w.run(t)
		eventually(t, "good to run", func() bool { return w.sup.Running() == 1 })
		eventually(t, "the panic to be logged", func() bool { return strings.Contains(w.logged(), "panic") })
	})
	t.Run("a bridge that stops by itself", func(t *testing.T) {
		w := newSupWorld(t, SupervisorConfig{RetryMin: 20 * time.Millisecond, RetryMax: 20 * time.Millisecond, Resync: 30 * time.Millisecond}, nil)
		w.connect(t, "a", "TA")
		w.connect(t, "b", "TB")
		w.run(t)
		eventually(t, "two", func() bool { return w.sup.Running() == 2 })
		w.factory.last("a").exit <- errors.New("the listener died")
		eventually(t, "a to be built again", func() bool { return w.factory.count("a") == 2 })
		if w.factory.count("b") != 1 {
			t.Fatal("b was restarted by a's failure")
		}
		eventually(t, "two again", func() bool { return w.sup.Running() == 2 })
	})
	t.Run("sealed secrets that do not open", func(t *testing.T) {
		w := newSupWorld(t, SupervisorConfig{RetryMin: time.Hour}, nil)
		w.connect(t, "good", "TG")
		o := w.connect(t, "bad", "TB")
		o.SealedAppToken = []byte("garbage")
		_ = w.orgs.Put(context.Background(), o)
		w.run(t)
		eventually(t, "good", func() bool { return w.sup.Running() == 1 })
		eventually(t, "the refusal to be logged", func() bool { return strings.Contains(w.logged(), "open the app token") })
		if org, _ := w.orgs.Get(context.Background(), "bad"); org.State != core.OrgConnected {
			t.Fatal("a key problem of the gateway disconnected an organization")
		}
	})
}

func TestARetryWaitsAndGrows(t *testing.T) {
	clock := core.NewFakeClock(t0)
	w := newSupWorld(t, SupervisorConfig{RetryMin: 10 * time.Second, RetryMax: 40 * time.Second}, nil)
	w.sup.clock = clock
	w.connect(t, "a", "TA")
	w.factory.fail("a", errors.New("down"))
	w.run(t)
	eventually(t, "the first failure", func() bool { return strings.Contains(w.logged(), "in=10s") })
	ctx := context.Background()
	w.sup.reconcile(ctx, "a") // too early
	if strings.Count(w.logged(), "down") != 1 {
		t.Fatalf("it was tried again at once:\n%s", w.logged())
	}
	for _, want := range []string{"in=20s", "in=40s", "in=40s"} {
		clock.Advance(time.Minute)
		w.sup.reconcile(ctx, "a")
		eventually(t, want, func() bool { return strings.Contains(w.logged(), want) })
	}
}

func TestRevokedTokensDisconnectOnlyThatOrg(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.connect(t, "a", "TA")
	w.connect(t, "b", "TB")
	w.run(t)
	eventually(t, "two", func() bool { return w.sup.Running() == 2 })

	w.factory.last("a").exit <- fmt.Errorf("listener stopped: %w", core.ErrAuthRevoked)
	eventually(t, "a to be disconnected", func() bool {
		o, _ := w.orgs.Get(context.Background(), "a")
		return o.State == core.OrgDisconnected && strings.Contains(o.Reason, "connect again")
	})
	eventually(t, "only b runs", func() bool { return w.sup.Running() == 1 })
	if o, _ := w.orgs.Get(context.Background(), "b"); o.State != core.OrgConnected {
		t.Fatal("b was disconnected")
	}
	if w.factory.count("a") != 1 {
		t.Fatal("a revoked organization was started again")
	}
}

func TestRevokedAtBuildDisconnects(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.connect(t, "a", "TA")
	w.factory.fail("a", fmt.Errorf("auth.test: %w", core.ErrAuthRevoked))
	w.run(t)
	eventually(t, "a to be disconnected", func() bool {
		o, _ := w.orgs.Get(context.Background(), "a")
		return o.State == core.OrgDisconnected
	})
}

func TestAnOldBridgesRevocationDoesNotDisconnectANewConnection(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	old := w.connect(t, "a", "TA")
	w.sup.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	// The admin connected again with new tokens, then the old bridge fails.
	w.connect(t, "a", "TA")
	seal, _ := w.sealer.Seal("a", core.FieldBotToken, []byte("xoxb-new"))
	cur, _ := w.orgs.Get(context.Background(), "a")
	cur.SealedBotToken = seal
	_ = w.orgs.Put(context.Background(), cur)
	w.sup.markDisconnected(old, core.ErrAuthRevoked)
	if o, _ := w.orgs.Get(context.Background(), "a"); o.State != core.OrgConnected {
		t.Fatal("the old bridge disconnected the new connection")
	}
	w.sup.markDisconnected(cur, core.ErrAuthRevoked)
	if o, _ := w.orgs.Get(context.Background(), "a"); o.State != core.OrgDisconnected {
		t.Fatal("the current bridge's revocation was ignored")
	}
	w.orgs.SetErr(errors.New("down"))
	w.sup.markDisconnected(cur, core.ErrAuthRevoked) // must not panic
}

func TestLinkStatesAreStored(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.connect(t, "a", "TA")
	w.link(t, "a", "talk", "C1")
	w.run(t)
	eventually(t, "a", func() bool { return w.sup.Running() == 1 })
	spec := w.factory.last("a").spec
	l := spec.Links[0]
	state := func() core.LinkRecord {
		links, _ := w.orgs.Links(context.Background(), "a")
		return links[0]
	}
	spec.Report(l, "")
	if got := state(); got.State != core.LinkRunning || got.Reason != "" {
		t.Fatalf("after running: %+v", got)
	}
	spec.Report(l, "not_member")
	if got := state(); got.State != core.LinkRefused || got.Reason != "not_member" {
		t.Fatalf("after a refusal: %+v", got)
	}
	// The same word again is not written again.
	w.orgs.SetErr(errors.New("down"))
	spec.Report(l, "not_member")
	w.orgs.SetErr(nil)
	// A store failure is logged, and the word is said again next time.
	spec.Report(l, "private")
	w.orgs.SetErr(errors.New("down"))
	spec.Report(l, "archived")
	w.orgs.SetErr(nil)
	spec.Report(l, "archived")
	if got := state(); got.Reason != "archived" {
		t.Fatalf("after a store failure: %+v", got)
	}
	// A link that was removed meanwhile is no error.
	_ = w.orgs.DeleteLink(context.Background(), "a", "talk")
	spec.Report(l, "")
}

func TestResyncFindsWhatWatchMissed(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{Resync: 30 * time.Millisecond}, func(o core.Orgs) core.Orgs { return silent{o} })
	w.run(t)
	w.connect(t, "a", "TA")
	eventually(t, "a to start with no event", func() bool { return w.sup.Running() == 1 })
	b := w.factory.last("a")
	_ = w.orgs.Delete(context.Background(), "a")
	select {
	case <-b.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("a deleted organization kept its bridge")
	}
}

func TestSupervisorStopsEveryBridgeBeforeItAnswers(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.connect(t, "a", "TA")
	w.connect(t, "b", "TB")
	w.run(t)
	eventually(t, "two", func() bool { return w.sup.Running() == 2 })
	if err := w.stop(t); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"a", "b"} {
		select {
		case <-w.factory.last(tenant).stopped:
		default:
			t.Fatalf("%s's bridge was still running when Run answered", tenant)
		}
	}
	if w.sup.Ready() == nil {
		t.Fatal("a stopped supervisor says it is ready")
	}
}

func TestAStopThatTakesTooLong(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{StopTimeout: 20 * time.Millisecond}, nil)
	w.factory.ignore = true
	w.connect(t, "a", "TA")
	w.run(t)
	eventually(t, "a", func() bool { return w.sup.Running() == 1 })
	_ = w.orgs.Delete(context.Background(), "a")
	eventually(t, "the timeout to be logged", func() bool { return strings.Contains(w.logged(), "did not stop in time") })
}

func TestASlowOrgDoesNotHoldBackOthers(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.factory.slow = make(chan struct{})
	w.connect(t, "slow", "TS")
	w.connect(t, "quick", "TQ")
	w.run(t)
	eventually(t, "quick to run while slow is still being built", func() bool { return w.sup.Running() == 1 })
	close(w.factory.slow)
	eventually(t, "slow", func() bool { return w.sup.Running() == 2 })
}

func TestSupervisorWatchFailures(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	w.orgs.SetErr(errors.New("down"))
	if err := w.sup.Run(context.Background()); err == nil {
		t.Fatal("Run worked with a store that cannot be watched")
	}
	// A store that cannot be read is tried again, and does not stop Run.
	w2 := newSupWorld(t, SupervisorConfig{Resync: 20 * time.Millisecond}, func(o core.Orgs) core.Orgs { return &flaky{Orgs: o} })
	w2.connect(t, "a", "TA")
	w2.run(t)
	eventually(t, "a to run after the store came back", func() bool { return w2.sup.Running() == 1 })
}

// flaky fails reads for a while: All, Get and Links.
type flaky struct {
	core.Orgs
	mu    sync.Mutex
	calls int
}

func (f *flaky) fail() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.calls <= 6
}

func (f *flaky) All(ctx context.Context) ([]core.Org, error) {
	if f.fail() {
		return nil, errors.New("down")
	}
	return f.Orgs.All(ctx)
}

func (f *flaky) Get(ctx context.Context, t string) (core.Org, error) {
	if f.fail() {
		return core.Org{}, errors.New("down")
	}
	return f.Orgs.Get(ctx, t)
}

func (f *flaky) Links(ctx context.Context, t string) ([]core.LinkRecord, error) {
	if f.fail() {
		return nil, errors.New("down")
	}
	return f.Orgs.Links(ctx, t)
}

func TestSupervisorWatchThatEnds(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, func(o core.Orgs) core.Orgs { return closing{o} })
	if err := w.sup.Run(context.Background()); err == nil {
		t.Fatal("Run answered nil after its watch ended on its own")
	}
}

type closing struct{ core.Orgs }

func (closing) Watch(context.Context) (<-chan string, error) {
	ch := make(chan string)
	close(ch)
	return ch, nil
}

func TestSupervisorProbes(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	h := w.sup.Handler()
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	if code, _ := get("/healthz"); code != 200 {
		t.Fatalf("healthz %d", code)
	}
	if code, _ := get("/readyz"); code != 503 {
		t.Fatalf("readyz before Run = %d, want 503", code)
	}
	w.connect(t, "a", "TA")
	w.run(t)
	eventually(t, "a", func() bool { return w.sup.Running() == 1 })
	if code, body := get("/readyz"); code != 200 || body != "ok\n" {
		t.Fatalf("readyz = %d %q", code, body)
	}
	_, metrics := get("/metrics")
	for _, want := range []string{"statefs_slack_gateway_orgs_running 1", "statefs_slack_gateway_orgs_started 1", "# TYPE statefs_slack_gateway_restarts_total counter"} {
		if !strings.Contains(metrics, want) {
			t.Errorf("%q is not in the metrics:\n%s", want, metrics)
		}
	}
}

func TestSignatureIgnoresLinkStateAndOrder(t *testing.T) {
	o := core.Org{Tenant: "t", SealedBotToken: []byte("a")}
	l1 := core.LinkRecord{Conversation: "a", Channel: "C1"}
	l2 := core.LinkRecord{Conversation: "b", Channel: "C2", Kinds: []string{"all"}}
	base := signature(o, []core.LinkRecord{l1, l2})
	if signature(o, []core.LinkRecord{l2, l1}) != base {
		t.Error("the order of links changes the signature")
	}
	l1.State, l1.Reason = core.LinkRunning, "x"
	if signature(o, []core.LinkRecord{l1, l2}) != base {
		t.Error("a link's state changes the signature")
	}
	l2.Kinds = []string{"post.report"}
	if signature(o, []core.LinkRecord{l1, l2}) == base {
		t.Error("a link's kinds do not change the signature")
	}
	o.SealedBotToken = []byte("b")
	if signature(o, []core.LinkRecord{l1, l2}) == signature(core.Org{Tenant: "t", SealedBotToken: []byte("a")}, []core.LinkRecord{l1, l2}) {
		t.Error("new tokens do not change the signature")
	}
}

// Work is Run without the HTTP server; OnLinkState tells each link's state;
// StopOnRevoked stops the bridge when a check finds the tokens revoked.
func TestRunnerWorkAndLinkStates(t *testing.T) {
	w := newWorld(t, one, core.Link{Conversation: "two", Channel: "CP"})
	var mu sync.Mutex
	states := map[string]string{}
	w.runner.cfg.OnLinkState = func(l core.Link, reason string) {
		mu.Lock()
		defer mu.Unlock()
		states[l.Conversation] = "state:" + reason
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.runner.Work(ctx) }()
	eventually(t, "one runs and two is refused", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return states["one"] == "state:" && states["two"] == "state:private"
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Work = %v after a clean stop", err)
	}
}

func TestRunnerStopsWhenTheTokensAreRevoked(t *testing.T) {
	w := newWorld(t, one, two)
	w.runner.cfg.StopOnRevoked = true
	for range 30 {
		w.slack.Fail("Channel", fmt.Errorf("slack conversations.info: token_revoked: %w", core.ErrAuthRevoked))
	}
	done := make(chan error, 1)
	go func() { done <- w.runner.Work(context.Background()) }()
	select {
	case err := <-done:
		if !errors.Is(err, core.ErrAuthRevoked) {
			t.Fatalf("Work = %v, want ErrAuthRevoked", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the runner did not stop")
	}
}

func TestRunnerKeepsTryingWhenNotAskedToStop(t *testing.T) {
	w := newWorld(t, one)
	for range 30 {
		w.slack.Fail("Channel", fmt.Errorf("token_revoked: %w", core.ErrAuthRevoked))
	}
	stop := w.start(t)
	time.Sleep(300 * time.Millisecond)
	if w.runner.Running() != 0 {
		t.Fatal("a link runs with revoked tokens")
	}
	if err := stop(); err != nil {
		t.Fatalf("v1's Run stopped with %v", err)
	}
}

// An organization that Add to Slack installed has no app-level token: the
// Supervisor builds its bridge with an empty AppToken, and the record
// says it takes HTTPS events.
func TestSupervisorRunsAnInstalledOrgWithNoAppToken(t *testing.T) {
	w := newSupWorld(t, SupervisorConfig{}, nil)
	seal := func(field, s string) []byte { b, _ := w.sealer.Seal("oa", field, []byte(s)); return b }
	o := core.Org{
		Tenant: "oa", TenantSlug: "oa-slug", TeamID: "TOA", TeamName: "oa", BotUserID: "U",
		SealedBotToken: seal(core.FieldBotToken, "xoxb-oa"), SealedIdentity: seal(core.FieldIdentity, "id-oa"), State: core.OrgConnected, CreatedBy: "dana",
	}
	if err := w.orgs.Put(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	w.connect(t, "byo", "TBYO")
	w.run(t)
	eventually(t, "both bridges", func() bool { return w.sup.Running() == 2 })
	oa, byo := w.factory.last("oa").spec, w.factory.last("byo").spec
	if oa.BotToken != "xoxb-oa" || oa.AppToken != "" || !oa.Org.HTTPEvents() || string(oa.Identity) != "id-oa" {
		t.Fatalf("the spec of the installed org: %+v", oa)
	}
	if byo.AppToken != "xapp-byo" || byo.Org.HTTPEvents() {
		t.Fatalf("the spec of the org with its own app: %+v", byo)
	}
	// a revocation of the installed org marks it disconnected, as for any other
	w.factory.last("oa").exit <- fmt.Errorf("inbox: app_uninstalled: %w", core.ErrAuthRevoked)
	eventually(t, "the installed org to be disconnected", func() bool {
		got, _ := w.orgs.Get(context.Background(), "oa")
		return got.State == core.OrgDisconnected
	})
}
