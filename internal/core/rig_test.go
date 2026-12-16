package core_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// rig is the use cases on the fakes, with one link running.
type rig struct {
	conv  *core.FakeConversations
	slack *core.FakeSlack
	jr    *core.FakeJournal
	clock *core.FakeClock
	state *core.State
	link  core.Link
	obs   *observed
}

// observed counts observations.
type observed struct {
	mu sync.Mutex
	n  map[string]int
}

func (o *observed) observe(x core.Observation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.n[x.What]++
}

func (o *observed) count(what string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.n[what]
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{
		conv:  core.NewFakeConversations("slack-gateway"),
		slack: core.NewFakeSlack(t0.Add(time.Hour)),
		jr:    core.NewFakeJournal(),
		clock: core.NewFakeClock(t0.Add(time.Hour)),
		obs:   &observed{n: map[string]int{}},
	}
	r.slack.AddChannel(core.Channel{ID: "C1", Name: "statefs", Member: true})
	r.slack.AddUser("U1", "Dana Fox")
	r.slack.AddUser("U2", "Eve")
	id := r.conv.Add("statefs")
	r.link = core.Link{Conversation: "statefs", ConversationID: id, Channel: "C1"}
	r.state = core.NewState(0, 0, r.clock)
	return r
}

func (r *rig) outbound(cfg core.OutboundConfig) *core.Outbound {
	cfg.State, cfg.Observe = r.state, r.obs.observe
	if cfg.Identity == "" {
		cfg.Identity = "slack-gateway"
	}
	return core.NewOutbound(cfg, r.conv, r.slack, r.jr, r.clock)
}

func (r *rig) inbound(cfg core.InboundConfig) *core.Inbound {
	cfg.State, cfg.Observe, cfg.Identity = r.state, r.obs.observe, "slack-gateway"
	in := core.NewInbound(cfg, r.conv, r.slack, r.jr, r.clock)
	in.Attach(r.link)
	return in
}

// started runs the first pass of the link, which sets its cursors at the
// head of the conversation and at the present, and answers the use cases.
func (r *rig) started(t *testing.T) (*core.Outbound, *core.Inbound) {
	t.Helper()
	out, in := r.outbound(core.OutboundConfig{}), r.inbound(core.InboundConfig{})
	if n, err := out.Pump(context.Background(), r.link); n != 0 || err != nil {
		t.Fatalf("first Pump = %d, %v", n, err)
	}
	if n, err := in.CatchUp(context.Background(), r.link); n != 0 || err != nil {
		t.Fatalf("first CatchUp = %d, %v", n, err)
	}
	return out, in
}

// post appends a parley-shaped post, as another member wrote it.
func (r *rig) post(id, kind, text string, mod func(*core.Post)) core.Post {
	p := core.Post{EventID: id, Kind: kind, Role: "assistant", Source: "claude-code", Identity: "arch", Participant: "reporter", TSMs: 1, Text: text, Position: -1}
	if mod != nil {
		mod(&p)
	}
	r.conv.Seed(r.link.ConversationID, p)
	return p
}

// advance moves the clock and the Slack ts forward together.
func (r *rig) rows() []core.Post { return r.conv.Rows(r.link.ConversationID) }
