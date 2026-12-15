package core

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Agent is an agent that posted in a conversation (SPEC-0005 §5).
type Agent struct {
	Handle     string    `json:"handle"`
	Session    string    `json:"session"`
	LastActive time.Time `json:"last_active"`
}

const (
	// agentWindow is how long after its last post an agent is in the list.
	agentWindow = 24 * time.Hour
	// agentBacklog is how many rows before the head the first read of a
	// conversation covers.
	agentBacklog = 5000
	agentPage    = 500
)

// Agents lists the agents of a conversation: the authors of the posts of
// the last 24 hours that did not come from Slack. It reads each row once,
// and only when somebody asks, so a link that nobody talks through costs
// nothing.
type Agents struct {
	conv  Conversations
	clock Clock

	mu  sync.Mutex
	log map[string]*agentLog // conversation id → its agents
}

type agentLog struct {
	next int64            // the next position to read
	by   map[string]Agent // session → its last handle and post
}

// NewAgents builds Agents.
func NewAgents(conv Conversations, clock Clock) *Agents {
	return &Agents{conv: conv, clock: clock, log: map[string]*agentLog{}}
}

// handleShape is a handle that can be typed in Slack and shown in an
// answer without any markup of Slack.
var handleShape = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// List answers the agents of the conversation of a link, ordered by handle
// and then by session id.
func (a *Agents) List(ctx context.Context, l Link) ([]Agent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	head, err := a.conv.Head(ctx, l.ConversationID)
	if err != nil {
		return nil, fmt.Errorf("head of %s: %w", l.Conversation, err)
	}
	g := a.log[l.ConversationID]
	if g == nil || g.next > head {
		g = &agentLog{next: max(head-agentBacklog, 0), by: map[string]Agent{}}
		a.log[l.ConversationID] = g
	}
	for g.next < head {
		posts, err := a.conv.Scan(ctx, l.ConversationID, g.next, agentPage)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", l.Conversation, err)
		}
		if len(posts) == 0 {
			g.next = head // the rest does not decode
			break
		}
		for _, p := range posts {
			g.take(p)
		}
		g.next = posts[len(posts)-1].Position + 1
	}

	now := a.clock.Now()
	out := make([]Agent, 0, len(g.by))
	for s, ag := range g.by {
		if now.Sub(ag.LastActive) > agentWindow {
			delete(g.by, s)
			continue
		}
		out = append(out, ag)
	}
	slices.SortFunc(out, func(x, y Agent) int {
		if c := strings.Compare(x.Handle, y.Handle); c != 0 {
			return c
		}
		return strings.Compare(x.Session, y.Session)
	})
	return out, nil
}

// take notes the author of a post. A post from Slack, a post with no full
// session id, and a handle that cannot be typed are left out.
func (g *agentLog) take(p Post) {
	if p.HasTag(TagSlack) || strings.HasPrefix(p.Participant, "slack:") || !IsSessionID(p.Session) || !handleShape.MatchString(p.Participant) {
		return
	}
	g.by[p.Session] = Agent{Handle: p.Participant, Session: p.Session, LastActive: time.UnixMilli(p.TSMs)}
}
