package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// This file is the picker of SPEC-0005 §4: the form that `/statefs ask`
// opens, and the question that a person sends with it. The API opens the
// form and puts the question in the inbox; the worker, which can read the
// conversation and the list of members, decides and carries it.

// AskForm is the form of `/statefs ask`.
type AskForm struct {
	// Channel is the Slack channel that the question goes to.
	Channel string
	// Agents are the agents to pick from, the last active first.
	Agents []Agent
	// Session is the agent that is picked already ("" for none), and Text
	// what the question holds already.
	Session, Text string
	// Now is when the form opens: each agent shows how long ago it was
	// active.
	Now time.Time
}

// AskForms opens forms in Slack, and reads what comes back from forms and
// buttons.
type AskForms interface {
	// OpenAsk shows the form to the person whose command Slack gave
	// trigger to. A trigger works for 3 seconds. It answers ErrTokenInvalid
	// when Slack refuses the token.
	OpenAsk(ctx context.Context, botToken, trigger string, f AskForm) error
	// ReadAsk reads what Slack sends when a person does something with a
	// form. ok is false when it is not a sent AskForm.
	ReadAsk(payload []byte) (a Ask, ok bool)
	// ReadDecision reads a click on Approve, Refuse or Revoke. ok is false
	// for anything else.
	ReadDecision(payload []byte) (d Decision, ok bool)
	// OpenRefuse shows the form for the reason to the person who clicked
	// Refuse (d.Trigger). Its errors are the ones of OpenAsk.
	OpenRefuse(ctx context.Context, botToken string, d Decision) error
	// ReadRefusal reads the sent form of OpenRefuse: the click on Refuse, with
	// the reason. ok is false for anything else.
	ReadRefusal(payload []byte) (d Decision, ok bool)
}

// Ask is a question that a person sent with the form.
type Ask struct {
	// ID is Slack's id of the form: one form is one question.
	ID string `json:"id"`
	// Team, Channel and User say where it was asked, and by whom.
	Team    string `json:"team"`
	Channel string `json:"channel"`
	User    string `json:"user"`
	// Session is the full session id of the agent that the person picked.
	Session string `json:"session"`
	// Text is what they wrote, with no markup of Slack.
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// Permalink answers the address of a message of the channel. The
	// adapter sets it; it is not stored.
	Permalink func(ts string) string `json:"-"`
}

const (
	// askType marks an inbox row that holds an Ask. Events.Handle stores
	// only bodies of the type event_callback, so no event can look like one.
	askType = "statefs_ask"
	// askTTL is how long the worker tries to carry a question. An older one
	// is refused: the person has moved on, and an agent must not wake late.
	askTTL = 10 * time.Minute
	// MaxAskText bounds the text of a question, in characters.
	MaxAskText = 3000
	// MaxAskAgents is the most agents that a form shows (Slack's limit).
	MaxAskAgents = 100
)

type askRow struct {
	Type string `json:"type"`
	Ask  Ask    `json:"ask"`
}

// askEvent is the inbox row of a question.
func askEvent(tenant string, a Ask) (InboxEvent, error) {
	b, err := json.Marshal(askRow{Type: askType, Ask: a})
	if err != nil {
		return InboxEvent{}, fmt.Errorf("write the question: %w", err)
	}
	return InboxEvent{EventID: "ask:" + a.ID, Tenant: tenant, Team: a.Team, Payload: b, ReceivedAt: a.At}, nil
}

// ParseAsk reads the question that an inbox row holds. ok is false for a
// row that holds an event of Slack.
func ParseAsk(payload []byte) (a Ask, ok bool) {
	var r askRow
	if json.Unmarshal(payload, &r) != nil || r.Type != askType {
		return Ask{}, false
	}
	return r.Ask, true
}

// ErrNotRunning: no running link has the channel now.
var ErrNotRunning = errors.New("no running link has the channel")

// askProgress is how far a question got. It lives in memory: the inbox row
// of a question stays until the question is done.
type askProgress struct {
	addr Address
	ts   string // the message in Slack
	base *Post  // the post before the address is put on it, nil until Slack has the message
	done bool
	at   time.Time
}

// Ask carries a question of the form: it shows the question in the channel
// in the name of the person, and posts it to the agent. The agent's answer
// comes in the thread of that message. It answers nil when the question is
// done: carried, or refused with a private answer to the person. After an
// error the caller tries the same question again; what is done already is
// not done twice, as long as the process lives.
func (i *Inbound) Ask(ctx context.Context, a Ask) error {
	now := i.clock.Now()
	late := now.Sub(a.At) > askTTL
	l, lock, ok := i.linkOf(a.Channel)
	if !ok && !late {
		return ErrNotRunning
	}
	refuse := func(note string) error {
		if i.cfg.Whisper != nil {
			_ = i.cfg.Whisper.Whisper(ctx, a.Channel, "", CleanID(a.User), note)
		}
		return nil
	}
	const tooLate = "statefs could not send your question to the agent. Type `/statefs ask` again."
	if !ok {
		return refuse(tooLate)
	}
	lock.Lock()
	defer lock.Unlock()
	if err := i.flush(ctx, l); err != nil {
		return err
	}
	g := i.progress(a, now)
	if g.done {
		return nil
	}
	if late && g.ts == "" {
		g.done = true
		return refuse(tooLate)
	}

	at := TSOf(a.At)
	asked := Message{Team: a.Team, Channel: a.Channel, TS: at, User: a.User}
	fresh := false // the address was decided in this call
	if g.addr.To == "" {
		if floor := i.cfg.State.InFloor(l); floor != "" && !TSAfter(at, floor) {
			g.done = true
			return refuse(tooLate) // asked while the channel was not public
		}
		if LooksSecret(a.Text) {
			g.done = true
			return refuse("Your question was not sent: it looks like it holds a password or a key.")
		}
		addr, err := i.cfg.Address.Pick(ctx, l, asked, a.Session)
		if err != nil {
			return fmt.Errorf("address: %w", err)
		}
		if addr.To == "" {
			g.done = true
			return refuse(addr.Note)
		}
		g.addr, fresh = addr, true
	}
	if !fresh {
		// A try after a failure: the right may have changed since the first
		// one. Decide it again, and do not count the question twice.
		addr, err := i.cfg.Address.Recheck(ctx, l, asked, a.Session)
		if err != nil {
			return fmt.Errorf("address: %w", err)
		}
		if addr.To == "" {
			g.done = true
			i.markNotSent(ctx, a, g)
			return refuse(addr.Note)
		}
		g.addr = addr
	}
	if g.ts == "" {
		ts, err := i.slack.Post(ctx, askMessage(a, g.addr.Handle))
		if errors.Is(err, ErrRejected) {
			g.done = true
			return refuse("Slack did not take your question, so it was not sent.")
		}
		if err != nil {
			return fmt.Errorf("show a question in %s: %w", l.Channel, err)
		}
		g.ts = ts
	}
	if g.base == nil {
		handle, err := i.handle(ctx, a.User, true)
		if err != nil {
			return err
		}
		m := Message{Team: a.Team, Channel: a.Channel, TS: g.ts, User: a.User, Text: EscapeSlack(a.Text)}
		if a.Permalink != nil {
			m.Permalink = a.Permalink(g.ts)
		}
		base := Translate(m, l, handle, i.cfg.State, i.cfg.MaxBytes)
		g.base = &base
	}
	post := g.addr.put(*g.base)
	_, err := i.append(ctx, l, post)
	if errors.Is(err, ErrKindNotAllowed) {
		g.done = true
		i.markNotSent(ctx, a, g)
		return refuse(noteKindNotAllowed)
	}
	if err != nil {
		return fmt.Errorf("append to %s: %w", l.Conversation, err)
	}
	g.done = true
	pair := Pair{EventID: post.EventID, Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, TS: g.ts, Dir: DirIn, Session: g.addr.To}
	i.cfg.State.Add(pair)
	i.cfg.Observe.tell(l, ObsCarried)
	i.cfg.Observe.tell(l, ObsAddressed)
	// The pair waits in memory when the journal does not take it now, so
	// the question is done here.
	_ = i.record(ctx, l, pairEntry(pair))
	return nil
}

// markNotSent edits the message that Slack shows for a question that was
// not given to the agent in the end (its writer lost the right between two
// tries). A courtesy: the person is told in private too.
func (i *Inbound) markNotSent(ctx context.Context, a Ask, g *askProgress) {
	if g.ts == "" {
		return
	}
	m := askMessage(a, g.addr.Handle)
	m.Context += " (not sent to the agent)"
	_ = i.slack.Update(ctx, g.ts, m)
}

// Running answers the links that take messages now.
func (i *Inbound) Running() []Link {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Collect(maps.Values(i.links))
}

// progress answers how far a question got, and forgets the questions that
// no row can bring back. The caller holds the lock of the link.
func (i *Inbound) progress(a Ask, now time.Time) *askProgress {
	i.mu.Lock()
	defer i.mu.Unlock()
	for id, g := range i.asks {
		if g.done && now.Sub(g.at) > 2*askTTL {
			delete(i.asks, id)
		}
	}
	g := i.asks[a.ID]
	if g == nil {
		g = &askProgress{at: now}
		i.asks[a.ID] = g
	}
	return g
}

// askMessage is how a question shows in its channel. The bot writes it, so
// it names the person and the agent.
func askMessage(a Ask, handle string) OutMessage {
	head := "<@" + CleanID(a.User) + "> asks *" + handle + "*"
	body := EscapeSlack(QuietBroadcasts(UnmaskLinks(strings.TrimSpace(a.Text))))
	return OutMessage{Channel: a.Channel, Context: head, Markdown: body, Fallback: cutEscaped(head+"\n"+body, FallbackBytes, "…")}
}
