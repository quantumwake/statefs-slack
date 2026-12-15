package slack

// Regression tests for the second review of PR #2 (finding N3). Each one
// failed on 5451117.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// N3: one catch-up pass over 2,000 new top-level messages costs about one
// conversations.history call for each 200 of them, and a pass with
// nothing new costs one call, not a re-read of the week's history.
func TestCatchUpHistoryCallsAreLinear(t *testing.T) {
	fs, c := newWorld(t)
	state := core.NewState(0, 0, core.SystemClock{})
	conv := core.NewFakeConversations("slack-gateway")
	link := core.Link{Conversation: "talk", ConversationID: conv.Add("talk"), Channel: "C1"}
	in := core.NewInbound(core.InboundConfig{State: state, PerUserPerMinute: 1 << 20}, conv, c, core.NewFakeJournal(), core.SystemClock{})
	in.Attach(link)
	if _, err := in.CatchUp(bg, link); err != nil { // the first start: the cursor at now
		t.Fatal(err)
	}
	const n = 2000
	for i := 0; i < n; i++ {
		fs.Say("C1", fmt.Sprintf("U%d", i%50), fmt.Sprintf("m%d", i), "")
	}

	calls := func() int { return fs.Calls()["conversations.history"] }
	before := calls()
	if got, err := in.CatchUp(bg, link); err != nil || got != n {
		t.Fatalf("CatchUp = %d, %v", got, err)
	}
	pass := calls() - before
	before = calls()
	if got, err := in.CatchUp(bg, link); err != nil || got != 0 {
		t.Fatalf("the next CatchUp = %d, %v", got, err)
	}
	idle := calls() - before

	// A thread sweep (the first pass of a run) reads the week once: about
	// n/200 calls again, not more.
	in.Detach("C1")
	in.Attach(link)
	before = calls()
	if got, err := in.CatchUp(bg, link); err != nil || got != 0 {
		t.Fatalf("the sweep pass = %d, %v", got, err)
	}
	sweep := calls() - before
	t.Logf("conversations.history calls: %d for a pass over %d new messages, %d for the next pass, %d for a thread sweep", pass, n, idle, sweep)
	if sweep > n/200+2 {
		t.Fatalf("%d history calls for a sweep of %d roots", sweep, n)
	}
	if pass > n/200+2 {
		t.Fatalf("%d history calls for %d new messages, want at most %d", pass, n, n/200+2)
	}
	if idle > 1 {
		t.Fatalf("%d history calls for a pass with nothing new, want 1", idle)
	}
}

// pagedHistory is a conversations.history of n top-level messages, ts
// 1000.000001 up. forward: with only oldest given, a page holds the
// messages closest to oldest and the cursor goes forward in time; else
// it holds the newest and the cursor goes back. Within a page the newest
// is first, as Slack answers. The calls whose numbers are in fail answer
// 429.
type pagedHistory struct {
	n       int
	forward bool
	fail    map[int]bool

	mu      sync.Mutex
	calls   int
	cursors []string // the cursor of each call
}

func (h *pagedHistory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	h.mu.Lock()
	h.calls++
	call := h.calls
	h.cursors = append(h.cursors, r.Form.Get("cursor"))
	h.mu.Unlock()
	if r.URL.Path == "/api/auth.test" {
		_, _ = w.Write([]byte(`{"ok":true,"team_id":"T1","user_id":"UBOT","url":"https://fake.slack.test/"}`))
		return
	}
	if h.fail[call] {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	oldest, _ := strconv.ParseFloat(r.Form.Get("oldest"), 64)
	limit, _ := strconv.Atoi(r.Form.Get("limit"))
	start, _ := strconv.Atoi(r.Form.Get("cursor"))
	var after []int // the messages after oldest, oldest first
	for i := 1; i <= h.n; i++ {
		if 1000+float64(i)/1e6 > oldest+1e-7 {
			after = append(after, i)
		}
	}
	if !h.forward {
		for a, b := 0, len(after)-1; a < b; a, b = a+1, b-1 {
			after[a], after[b] = after[b], after[a]
		}
	}
	end := min(start+limit, len(after))
	chunk := after[min(start, end):end]
	var msgs []map[string]any
	for k := len(chunk) - 1; k >= 0; k-- { // newest first in the page
		msgs = append(msgs, map[string]any{"type": "message", "user": "U1", "text": "m", "ts": fmt.Sprintf("1000.%06d", chunk[k])})
	}
	if !h.forward {
		msgs = msgs[:0]
		for _, i := range chunk {
			msgs = append(msgs, map[string]any{"type": "message", "user": "U1", "text": "m", "ts": fmt.Sprintf("1000.%06d", i)})
		}
	}
	out := map[string]any{"ok": true, "messages": msgs, "has_more": end < len(after)}
	if end < len(after) {
		out["response_metadata"] = map[string]any{"next_cursor": strconv.Itoa(end)}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (h *pagedHistory) client(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewClient(ClientConfig{APIURL: srv.URL + "/api", BotToken: "xoxb-test"})
}

// historyCalls answers the calls after auth.test.
func (h *pagedHistory) historyCalls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls - 1
}

// N3: a 429 in the middle of the pages waits for Retry-After and asks for
// the same page again; the read finishes and does not start over.
func TestHistoryResumesAtTheSameCursorAfterA429(t *testing.T) {
	h := &pagedHistory{n: 450, fail: map[int]bool{3: true}} // auth.test, page 1, then a 429
	c := h.client(t)
	var waits []time.Duration
	var told []string
	c.cfg.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	c.cfg.OnRateLimited = func(ch string) { told = append(told, ch) }
	got, err := c.History(bg, "C1", "", 1000)
	if err != nil {
		t.Fatalf("History under a 429: %v", err)
	}
	if len(got) != 450 || got[0].TS != "1000.000001" || got[449].TS != "1000.000450" {
		t.Fatalf("%d messages, first %s", len(got), got[0].TS)
	}
	if len(waits) != 1 || waits[0] != time.Second || len(told) != 1 || told[0] != "C1" {
		t.Fatalf("waits %v, told %v: want one wait of Retry-After, for C1", waits, told)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.calls != 5 || h.cursors[2] != h.cursors[3] || h.cursors[3] == "" {
		t.Fatalf("calls %d, cursors %q: want the page after the 429 asked again at its own cursor", h.calls, h.cursors)
	}
}

// N3: History stops reading once it holds the oldest max messages after
// after, when Slack's pages run forward in time.
func TestHistoryStopsAtMax(t *testing.T) {
	h := &pagedHistory{n: 1000, forward: true}
	got, err := h.client(t).History(bg, "C1", "1000.000100", 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 200 || got[0].TS != "1000.000101" || got[199].TS != "1000.000300" {
		t.Fatalf("%d messages, %s to %s", len(got), got[0].TS, got[len(got)-1].TS)
	}
	if calls := h.historyCalls(); calls > 2 {
		t.Fatalf("%d history calls for the oldest 200 messages, want at most 2", calls)
	}
}

// When Slack's pages run back in time, History still answers the oldest
// max messages after after.
func TestHistoryAnswersTheOldestWhenPagesRunBack(t *testing.T) {
	h := &pagedHistory{n: 1000}
	got, err := h.client(t).History(bg, "C1", "1000.000100", 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 200 || got[0].TS != "1000.000101" || got[199].TS != "1000.000300" {
		t.Fatalf("%d messages, %s to %s", len(got), got[0].TS, got[len(got)-1].TS)
	}
}

// A wait for Retry-After ends with the context.
func TestHistoryWaitEndsWithTheContext(t *testing.T) {
	h := &pagedHistory{n: 10, fail: map[int]bool{2: true}} // auth.test, then a 429
	c := h.client(t)
	c.cfg.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if _, err := c.History(bg, "C1", "", 10); err != context.Canceled {
		t.Fatalf("a wait that ended: %v", err)
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if err := sleep(ctx, time.Hour); err == nil {
		t.Fatal("sleep ignored the context")
	}
	if err := sleep(bg, time.Millisecond); err != nil {
		t.Fatal(err)
	}
}
