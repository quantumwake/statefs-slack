package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

var t0 = time.Now()

// world is the bridge's use cases on core fakes, joined by a Runner.
type world struct {
	conv   *core.FakeConversations
	slack  *core.FakeSlack
	state  *core.State
	in     *core.Inbound
	out    *core.Outbound
	met    *Metrics
	runner *Runner
	lis    *fakeListener
	addr   string
	order  *orderLog
}

type orderLog struct {
	mu sync.Mutex
	l  []string
}

func (o *orderLog) add(s string) { o.mu.Lock(); o.l = append(o.l, s); o.mu.Unlock() }
func (o *orderLog) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.l...)
}

type fakeListener struct {
	order *orderLog
	fail  chan error
	up    bool
	mu    sync.Mutex
}

func (f *fakeListener) Run(ctx context.Context) error {
	f.mu.Lock()
	f.up = true
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		f.order.add("listener stopped")
		return ctx.Err()
	case err := <-f.fail:
		return err
	}
}

func (f *fakeListener) Connected() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.up }

// loggingIn notes when the inbound side is detached, for the stop order.
type loggingIn struct {
	*core.Inbound
	order *orderLog
}

func (l loggingIn) Detach(ch string) { l.order.add("link stopped"); l.Inbound.Detach(ch) }

func newWorld(t *testing.T, links ...core.Link) *world {
	t.Helper()
	w := &world{
		conv: core.NewFakeConversations("slack-gateway"), slack: core.NewFakeSlack(time.Now()),
		met: NewMetrics(), order: &orderLog{},
	}
	w.lis = &fakeListener{order: w.order, fail: make(chan error, 1)}
	clock := core.SystemClock{}
	w.state = core.NewState(0, 0, clock)
	w.out = core.NewOutbound(core.OutboundConfig{Identity: "slack-gateway", State: w.state, Observe: w.met.Observe, Pace: time.Millisecond}, w.conv, w.slack, core.NewFakeJournal(), clock)
	w.in = core.NewInbound(core.InboundConfig{State: w.state, Observe: w.met.Observe}, w.conv, w.slack, core.NewFakeJournal(), clock)

	w.slack.AddChannel(core.Channel{ID: "C1", Name: "one", Member: true})
	w.slack.AddChannel(core.Channel{ID: "C2", Name: "two", Member: true})
	w.slack.AddChannel(core.Channel{ID: "CP", Name: "partner", ExtShared: true, Member: true})
	w.conv.Add("one")
	w.conv.Add("two")

	buf := &bytes.Buffer{}
	w.runner = NewRunner(Config{
		Links: links, Recheck: 40 * time.Millisecond, CatchUp: 50 * time.Millisecond, WaitFor: 20 * time.Millisecond, ShutdownTimeout: time.Second,
	}, Parts{
		Checker: core.NewLinks(w.conv, w.slack), Out: w.out, In: loggingIn{w.in, w.order}, Waiter: w.conv,
		Cursors: w.state, Listener: w.lis, Metrics: w.met, Clock: clock,
		Log: slog.New(slog.NewTextHandler(buf, nil)),
	})
	return w
}

// start runs the Runner and answers a function that stops it and answers
// its result.
func (w *world) start(t *testing.T) func() error {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w.addr = ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.runner.Run(ctx, ln) }()
	var once sync.Once
	var result error
	stop := func() error {
		once.Do(func() { cancel(); result = <-done })
		return result
	}
	t.Cleanup(func() { _ = stop() })
	return stop
}

func (w *world) get(t *testing.T, path string) (int, string) {
	t.Helper()
	resp, err := http.Get("http://" + w.addr + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("gave up waiting for %s", what)
}

var (
	one = core.Link{Conversation: "one", Channel: "C1"}
	two = core.Link{Conversation: "two", Channel: "C2"}
)

func TestRunsLinksAndMirrorsBothWays(t *testing.T) {
	w := newWorld(t, one, two)
	stop := w.start(t)
	eventually(t, "both links", func() bool { return w.runner.Running() == 2 })

	if code, body := w.get(t, "/readyz"); code != 200 || body != "ok\n" {
		t.Fatalf("readyz %d %q", code, body)
	}
	if code, _ := w.get(t, "/healthz"); code != 200 {
		t.Fatal("healthz")
	}

	// Out: a post appears in Slack.
	id, _ := w.conv.Resolve(context.Background(), "one")
	w.conv.Seed(id, core.Post{EventID: "E1", Kind: "post.report", Participant: "arch", Text: "hello slack", Position: -1})
	eventually(t, "the post in Slack", func() bool { return len(w.slack.Sent()) == 1 })

	// In: a Slack message is queued by the listener and arrives.
	m := w.slack.Say("C2", "U1", "hello conversation")
	w.slack.AddUser("U1", "dana")
	if !w.in.Enqueue(m) {
		t.Fatal("the in queue refused the message")
	}
	id2, _ := w.conv.Resolve(context.Background(), "two")
	eventually(t, "the message in the conversation", func() bool { return len(w.conv.Rows(id2)) == 1 })

	// A message that the listener never got is read from history.
	w.slack.Say("C1", "U1", "missed by the listener")
	eventually(t, "catch-up", func() bool {
		for _, p := range w.conv.Rows(id) {
			if p.Text == "missed by the listener" {
				return true
			}
		}
		return false
	})

	_, metrics := w.get(t, "/metrics")
	for _, want := range []string{
		`statefs_slack_out_sent_total{conversation="one"} 1`, `statefs_slack_in_carried_total{conversation="two"} 1`,
		"statefs_slack_links_running 2", "statefs_slack_socket_connected 1", "# TYPE statefs_slack_in_catch_up_total counter",
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("%q is not in the metrics:\n%s", want, metrics)
		}
	}

	if err := stop(); err != nil {
		t.Fatalf("a clean stop answered %v", err)
	}
}

func TestARefusedLinkDoesNotStopTheOthers(t *testing.T) {
	shared := core.Link{Conversation: "one", Channel: "CP"}
	w := newWorld(t, shared, two)
	w.start(t)
	eventually(t, "the public link", func() bool { return w.runner.Running() == 1 })
	time.Sleep(150 * time.Millisecond) // several rechecks
	if w.runner.Running() != 1 {
		t.Fatal("the shared link runs")
	}
	if code, _ := w.get(t, "/readyz"); code != 200 {
		t.Fatal("one link runs: ready")
	}
	_, metrics := w.get(t, "/metrics")
	if !strings.Contains(metrics, `statefs_slack_links_refused_total{reason="shared"}`) {
		t.Fatalf("no refusal counted:\n%s", metrics)
	}
	// The link is refused each time and logged once for its reason.
	w.runner.mu.Lock()
	defer w.runner.mu.Unlock()
	if w.runner.state["one"] != "shared" {
		t.Fatalf("state %v", w.runner.state)
	}
}

func TestNotReadyUntilALinkRuns(t *testing.T) {
	shared := core.Link{Conversation: "one", Channel: "CP"}
	w := newWorld(t, shared)
	w.start(t)
	time.Sleep(100 * time.Millisecond)
	code, body := w.get(t, "/readyz")
	if code != 503 || !strings.Contains(body, "no link runs") {
		t.Fatalf("%d %q", code, body)
	}
	// The channel becomes public: the next check starts the link.
	w.slack.AddChannel(core.Channel{ID: "CP", Name: "priv", Member: true})
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	if code, _ := w.get(t, "/readyz"); code != 200 {
		t.Fatal("ready now")
	}
}

func TestRevokedGrantStopsOnlyThatLink(t *testing.T) {
	w := newWorld(t, one, two)
	w.start(t)
	eventually(t, "both links", func() bool { return w.runner.Running() == 2 })

	w.conv.Deny("one", true)
	eventually(t, "one link left", func() bool { return w.runner.Running() == 1 })
	id, _ := w.conv.Resolve(context.Background(), "two")
	w.conv.Seed(id, core.Post{EventID: "E1", Kind: "post.report", Text: "still going", Position: -1})
	eventually(t, "the other link still posts", func() bool { return len(w.slack.Sent()) == 1 })
	if w.in.Enqueue(core.Message{Channel: "C1"}) {
		t.Fatal("the stopped link takes messages")
	}

	// The grant is back: the link starts again.
	w.conv.Deny("one", false)
	eventually(t, "both links again", func() bool { return w.runner.Running() == 2 })
}

func TestOutLoopBacksOffAndRetries(t *testing.T) {
	w := newWorld(t, one)
	w.start(t)
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	id, _ := w.conv.Resolve(context.Background(), "one")
	time.Sleep(30 * time.Millisecond)
	w.slack.FailPost(errors.New("slack is down"))
	w.conv.Seed(id, core.Post{EventID: "E1", Kind: "post.report", Text: "after the error", Position: -1})
	// The first retry comes after 1 second (the back-off minimum).
	eventually(t, "the retry", func() bool { return len(w.slack.Sent()) == 1 })
}

func TestStopOrder(t *testing.T) {
	w := newWorld(t, one)
	stop := w.start(t)
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got := w.order.get()
	if len(got) != 2 || got[0] != "listener stopped" || got[1] != "link stopped" {
		t.Fatalf("stop order %v: the listener stops first, then the links", got)
	}
}

func TestAListenerFailureEndsTheRun(t *testing.T) {
	w := newWorld(t, one)
	stop := w.start(t)
	eventually(t, "the link", func() bool { return w.runner.Running() == 1 })
	w.lis.fail <- errors.New("socket gone")
	eventually(t, "the run to end", func() bool {
		_, err := http.Get("http://" + w.addr + "/healthz")
		return err != nil
	})
	if err := stop(); err == nil || !strings.Contains(err.Error(), "socket gone") {
		t.Fatalf("%v", err)
	}
}

func TestAServerFailureEndsTheRun(t *testing.T) {
	w := newWorld(t, one)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	_ = ln.Close() // Serve fails at once
	err := w.runner.Run(context.Background(), ln)
	if err == nil || !strings.Contains(err.Error(), "serve") {
		t.Fatalf("%v", err)
	}
}

func TestMetricsFormat(t *testing.T) {
	m := NewMetrics()
	m.Observe(core.Observation{Link: core.Link{Conversation: "c"}, What: core.ObsSent})
	m.Observe(core.Observation{Link: core.Link{Conversation: "c"}, What: core.ObsSent})
	m.Observe(core.Observation{What: core.ObsOutOfLink})
	m.Observe(core.Observation{Link: core.Link{Conversation: "c"}, What: core.ObsInRateLimited})
	m.Observe(core.Observation{What: "something else"})
	m.Refused("private")
	m.BadRow()
	var b bytes.Buffer
	m.Write(&b)
	out := b.String()
	for _, want := range []string{
		"# HELP statefs_slack_out_sent_total Posts sent", `statefs_slack_out_sent_total{conversation="c"} 2`,
		"statefs_slack_in_unlinked_total 1", `statefs_slack_in_rate_limited_total{conversation="c"} 1`, `statefs_slack_links_refused_total{reason="private"} 1`, "statefs_slack_bad_rows_total 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "something else") {
		t.Error("an unknown observation was counted")
	}
}

// A private channel that the bot is in runs as a public one does, both ways.
func TestAPrivateChannelRuns(t *testing.T) {
	staff := core.Link{Conversation: "one", Channel: "GSTAFF"}
	w := newWorld(t, staff)
	w.slack.AddChannel(core.Channel{ID: "GSTAFF", Name: "staff", Private: true, Member: true})
	w.slack.AddUser("U1", "dana")
	w.start(t)
	eventually(t, "the private link", func() bool { return w.runner.Running() == 1 })
	w.in.Enqueue(w.slack.Add(core.Message{Channel: "GSTAFF", User: "U1", Text: "from the staff", TS: core.TSOf(time.Now())}))
	eventually(t, "the message in statefs", func() bool { return slices.Contains(rowTexts(w, "one"), "from the staff") })
}
