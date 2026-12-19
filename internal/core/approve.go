package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// This file is the usual approval of SPEC-0006: an agent asks a question
// with the tag approve, Slack shows it with two buttons, and the click of a
// person who has the Approve permission of the link becomes one answer to
// that agent.

// TagApprove, on a post.question of an agent, asks for an approval.
const TagApprove = "approve"

// What a person decided (content.slack.decision).
const (
	DecisionApproved = "approved"
	DecisionRefused  = "refused"
	// DecisionRevoked takes an approval back (SPEC-0010). It is a second
	// decision on the question, and it wins whatever its order.
	DecisionRevoked = "revoked"
)

// Keys of content.slack of a decision (SPEC-0010).
const (
	keyDecidedAt = "decided_at" // when the gateway got the click
	keyReason    = "reason"     // why the person refused, when they said it
)

// decidedAtForm is how decided_at is written: UTC, with milliseconds, the
// same time as ts_ms of the row.
const decidedAtForm = "2006-01-02T15:04:05.000Z"

// MaxReason bounds the reason of a refusal, in characters.
const MaxReason = 500

// questionTTL is how long a question can be approved.
const questionTTL = 24 * time.Hour

// IsApprovalQuestion tells if a post asks for an approval that can be
// answered with a button: the answer goes to the session that asked. It is
// a post.question with the tag approve, or a post.ask_… (SPEC-0008 §3).
func IsApprovalQuestion(p Post) bool {
	asks := IsAskKind(p.Kind) || (p.Kind == kindQuestion && p.HasTag(TagApprove))
	return asks && IsSessionID(p.Session)
}

// Decision is a click on Approve or Revoke, or the form that Refuse opens.
type Decision struct {
	// ID names the click: Slack can send it again.
	ID string `json:"id"`
	// Team, Channel and TS are the message with the buttons, and User is who
	// clicked. Slack signed them.
	Team    string `json:"team"`
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	User    string `json:"user"`
	// Question is the event id of the question, as the button holds it.
	Question string `json:"question"`
	// Decided is DecisionApproved, DecisionRefused or DecisionRevoked.
	Decided string `json:"decided"`
	// Shown is the mark of the action that the message showed (OutMessage).
	Shown string `json:"shown,omitempty"`
	// Reason is why the person refused, or "".
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at"`
	// Trigger opens a form for the person who clicked, for 3 seconds. It is
	// never stored.
	Trigger string `json:"-"`
}

// decisionType marks an inbox row that holds a Decision (see askType).
const decisionType = "statefs_decision"

type decisionRow struct {
	Type     string   `json:"type"`
	Decision Decision `json:"decision"`
}

// decisionEvent is the inbox row of a click.
func decisionEvent(tenant string, d Decision) (InboxEvent, error) {
	b, err := json.Marshal(decisionRow{Type: decisionType, Decision: d})
	if err != nil {
		return InboxEvent{}, fmt.Errorf("write the decision: %w", err)
	}
	sum := sha256.Sum256([]byte(d.ID))
	return InboxEvent{EventID: "decide:" + hex.EncodeToString(sum[:16]), Tenant: tenant, Team: d.Team, Payload: b, ReceivedAt: d.At}, nil
}

// ParseDecision reads the click that an inbox row holds. ok is false for
// any other row.
func ParseDecision(payload []byte) (d Decision, ok bool) {
	var r decisionRow
	if json.Unmarshal(payload, &r) != nil || r.Type != decisionType {
		return Decision{}, false
	}
	return r.Decision, true
}

// DecisionID is the event id of the answer to a question: a question has
// one answer, so a repeat append is a duplicate that readers remove.
func DecisionID(question string, at time.Time) string {
	return eventID(at.UnixMilli(), "decision/"+question)
}

// decisionPost is the answer to a question. The member's writer stamp on
// the stored row is the gateway's seat, which no other seat can write: an
// agent that checks an approval reads that stamp.
func decisionPost(q Post, d Decision, handle, member string) Post {
	who := CleanID(d.User)
	info := map[string]any{
		"team": d.Team, "channel": d.Channel, "ts": d.TS, "user": who,
		"member": member, "address": AddressButton, "decision": d.Decided, "question": q.EventID,
		// The place of the question that was shown: a number that nobody
		// can choose. An agent compares it with where its own was stored.
		"position":   q.Position,
		keyDecidedAt: d.At.UTC().Format(decidedAtForm),
	}
	text, id := decisionWord(d.Decided)+" in Slack by "+member+".", DecisionID(q.EventID, time.UnixMilli(q.TSMs))
	switch d.Decided {
	case DecisionRevoked:
		id = revokeID(q)
	case DecisionRefused:
		if d.Reason != "" {
			info[keyReason] = d.Reason
			text += " Reason from " + member + ": " + d.Reason
		}
	}
	if needs, _ := ApprovalNeeds(q); needs != "" {
		if a, why := ActionOf(q, needs); why == "" {
			info[keyAction] = a.stored
		}
	}
	if name := CleanHandle(handle); name != "" {
		info["name"] = name
	}
	kind := kindAnswer
	if IsAskKind(q.Kind) {
		kind, info[keyQuestionKind] = kindDecision, q.Kind
	} else if needs, _ := ApprovalNeeds(q); needs != "" {
		info[keyNeeds] = needs // the permission that the question needed
	}
	return Post{
		EventID: id, Kind: kind, Role: "user", Source: SourceBridge,
		Participant: SlackParticipant(handle, who), Identity: "slack:" + who,
		Tags: []string{TagBridge, TagSlack, TagExternal, TagApprove}, TSMs: d.At.UnixMilli(),
		Text: text, Position: -1,
		To: q.Session, ReplyTo: q.EventID, Content: map[string]any{"slack": info},
	}
}

// Decide carries a click on Approve, Refuse or Revoke: it checks the person,
// answers the agent one time, and shows the decision on the message. It
// answers nil when the click is done: carried, or refused with a private
// answer. After an error the caller tries the same click again.
func (i *Inbound) Decide(ctx context.Context, d Decision) error {
	late := i.clock.Now().Sub(d.At) > askTTL
	l, lock, ok := i.linkOf(d.Channel)
	// A revocation is tried for as long as an approval can last: to give up
	// leaves a permission that a person took away.
	if !ok && (!late || d.Decided == DecisionRevoked && i.clock.Now().Sub(d.At) < maxActionWindow()) {
		return ErrNotRunning
	}
	refuse := func(note string) error {
		if i.cfg.Whisper != nil {
			_ = i.cfg.Whisper.Whisper(ctx, d.Channel, "", CleanID(d.User), note)
		}
		return nil
	}
	const (
		tooLate  = "statefs could not take your click in time. Click again."
		answered = "Somebody has already answered this question."
	)
	if !ok && d.Decided == DecisionRevoked {
		return refuse("statefs could not take your click on Revoke in time. The approval has ended now.")
	}
	if !ok {
		return refuse(tooLate)
	}
	lock.Lock()
	defer lock.Unlock()
	if err := i.flush(ctx, l); err != nil {
		return err
	}
	switch d.Decided {
	case DecisionApproved, DecisionRefused:
	case DecisionRevoked:
		return i.revoke(ctx, l, d, refuse)
	default:
		return nil
	}
	// An answer that failed may be stored all the same, and only the reply
	// was lost. So the first decision on a question is the one that counts:
	// whichever click comes next stores that one, never another.
	w, began := i.decidingOf(l.ConversationID, d.Question)
	switch {
	case began:
	case late:
		return refuse(tooLate)
	case i.cfg.State.Decided(l.ConversationID, d.Question):
		return refuse(answered)
	default:
		q, err := i.question(ctx, l, d)
		if errors.Is(err, ErrNotFound) {
			return refuse("This question cannot be answered any more. Ask the agent to ask again.")
		}
		if err != nil {
			return err
		}
		// What the question needs is read from the row that was stored, never
		// from the button. A needs that is not known is never a usual
		// approval.
		needs, known := ApprovalNeeds(q)
		if !known {
			return refuse("This question asks for something that statefs does not know, so it cannot be answered here. Ask the agent to ask again.")
		}
		if needs != "" && d.Decided == DecisionApproved {
			if _, why := ActionOf(q, needs); why != "" {
				return refuse(why + ", so nobody can approve this question. Ask the agent to ask again, and to name the action.")
			}
			// An older version of the gateway showed questions with no action.
			// The person approves what the message said, so it must say it.
			if m, ok := Render(q, l, i.cfg.State, MarkdownBlockBytes); !ok || m.Shown != d.Shown {
				if !ok || i.slack.Update(ctx, d.TS, m) != nil {
					return refuse("Your click did not count: this message does not show what you approve. Ask the agent to ask again.")
				}
				return refuse("Your click did not count: the message did not show what you approve. It shows it now. Read it, and click again.")
			}
		}
		// A refusal is the safe side: the person who may answer a usual
		// question may refuse any question. Only an approval needs the
		// permission that the question names.
		perm := PermApprove
		if needs != "" && d.Decided != DecisionRefused {
			perm = needs
		}
		member, why, err := i.cfg.Address.MayDecide(ctx, l, d.User, d.At, perm)
		if err != nil {
			return err
		}
		if why != "" {
			return refuse(why)
		}
		handle, err := i.handle(ctx, d.User, true)
		if err != nil {
			return err
		}
		w = deciding{click: d, question: q, member: member, answer: decisionPost(q, d, handle, member)}
		i.setDeciding(l.ConversationID, d.Question, w)
	}
	stored, err := i.append(ctx, l, w.answer)
	if errors.Is(err, ErrKindNotAllowed) {
		// Nothing is stored, and a new try gets the same answer. The question
		// keeps its buttons: an admin can allow the kind, and then a click
		// counts.
		i.setDeciding(l.ConversationID, d.Question, deciding{})
		return refuse(noteKindNotAllowed)
	}
	if err == nil && postInfo(stored, "decision") != w.click.Decided {
		// An earlier decision is in the conversation, and this one is not.
		i.setDeciding(l.ConversationID, d.Question, deciding{})
		i.cfg.State.SetDecided(l.ConversationID, d.Question)
		return refuse(answered)
	}
	if err != nil {
		return fmt.Errorf("append to %s: %w", l.Conversation, err)
	}
	i.setDeciding(l.ConversationID, d.Question, deciding{})
	i.cfg.State.SetDecided(l.ConversationID, d.Question)
	i.cfg.Observe.tell(l, ObsDecided)
	// The row waits in memory when the journal does not take it now.
	_ = i.record(ctx, l, JournalEntry{Type: EntryDecision, Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, EventID: d.Question, TS: w.click.TS, Dir: w.click.Decided, Position: unixMilli(windowEnd(w.question, w.answer))})

	// The message loses its buttons. A courtesy: a click on a button that
	// stayed is answered in private.
	i.show(ctx, l, w.click.TS, w.question, w.answer, nil)
	if w.click.ID != d.ID {
		return refuse(answered)
	}
	return nil
}

// unixMilli is the time in Unix milliseconds, and 0 for the zero time.
func unixMilli(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// question reads the question that a click answers (shown), when it is young
// enough, else ErrNotFound.
func (i *Inbound) question(ctx context.Context, l Link, d Decision) (Post, error) {
	if d.At.Sub(TSTime(d.TS)) > questionTTL {
		return Post{}, ErrNotFound
	}
	return i.shown(ctx, l, d.TS, d.Question)
}

// shown reads the question of a message from the conversation itself. It
// answers ErrNotFound unless the bridge showed this very post in this very
// message, and it asks for an approval.
func (i *Inbound) shown(ctx context.Context, l Link, ts, question string) (Post, error) {
	pair, ok := i.cfg.State.Post(l.Channel, ts)
	// A pair with no position (an old journal row) cannot be checked: the
	// safe side is to refuse.
	if !ok || pair.Dir != DirOut || pair.Position == NoPosition || pair.EventID != question {
		return Post{}, ErrNotFound
	}
	posts, err := i.conv.Scan(ctx, l.ConversationID, pair.Position, 1)
	if err != nil {
		return Post{}, fmt.Errorf("read the question in %s: %w", l.Conversation, err)
	}
	if len(posts) != 1 || posts[0].EventID != question || !IsApprovalQuestion(posts[0]) {
		return Post{}, ErrNotFound
	}
	// The row that was shown must be the first one with its id.
	first, err := IsFirstRow(ctx, i.conv, i.cfg.State, l, posts[0])
	if err != nil {
		return Post{}, err
	}
	if !first {
		return Post{}, ErrNotFound
	}
	return posts[0], nil
}

// deciding is a decision whose answer is not stored for certain yet.
type deciding struct {
	click    Decision
	question Post
	member   string
	answer   Post
}

func (i *Inbound) decidingOf(conversationID, question string) (w deciding, ok bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	w, ok = i.deciding[decidedKey(conversationID, question)]
	return w, ok
}

// setDeciding keeps a decision, or forgets it when it is the zero value.
func (i *Inbound) setDeciding(conversationID, question string, w deciding) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if w.click.ID == "" {
		delete(i.deciding, decidedKey(conversationID, question))
		return
	}
	i.deciding[decidedKey(conversationID, question)] = w
}

func decisionWord(decided string) string {
	switch decided {
	case DecisionRefused:
		return "Refused"
	case DecisionRevoked:
		return "Revoked"
	}
	return "Approved"
}
