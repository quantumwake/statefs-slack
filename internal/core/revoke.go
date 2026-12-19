package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// This file is what follows an approval of an action (SPEC-0010): the button
// Revoke, which takes the approval back while its window is open, and the
// message in Slack, which shows what the conversation holds.

// revokeID is the event id of the revocation of an approval. A retry writes
// the same id. It proves nothing: an agent can compute it. The writer stamp
// is the proof.
func revokeID(q Post) string { return eventID(q.TSMs, "revoked/"+q.EventID) }

// answersTo reads the decisions that the bridge stored for a question: the
// first answer, and the revocation. Each is nil when there is none.
func (i *Inbound) answersTo(ctx context.Context, l Link, q Post) (answer, revoked *Post, err error) {
	for from := q.Position + 1; ; {
		posts, err := i.conv.Scan(ctx, l.ConversationID, from, 500)
		if err != nil {
			return nil, nil, fmt.Errorf("read the answers in %s: %w", l.Conversation, err)
		}
		if len(posts) == 0 {
			return answer, revoked, nil
		}
		for k := range posts {
			p := posts[k]
			from = p.Position + 1
			if !IsOwnRow(p, i.cfg.Identity) || p.ReplyTo != q.EventID || postInfo(p, "question") != q.EventID {
				continue
			}
			switch decided := postInfo(p, "decision"); {
			case decided == DecisionRevoked && revoked == nil:
				revoked = &p
			case decided != "" && decided != DecisionRevoked && answer == nil:
				answer = &p
			}
		}
	}
}

// windowEnd is when the approval of a question ends: the zero time when the
// answer is not an approval, or is a usual one.
func windowEnd(q, answer Post) time.Time {
	needs, _ := ApprovalNeeds(q)
	if window := ActionWindow(needs); window > 0 && postInfo(answer, "decision") == DecisionApproved {
		return time.UnixMilli(answer.TSMs).Add(window)
	}
	return time.Time{}
}

// revoke carries a click on Revoke. It only takes a permission away, so the
// person who may refuse a question may revoke its approval. The conversation
// says if there is an approval, never the button.
func (i *Inbound) revoke(ctx context.Context, l Link, d Decision, refuse func(string) error) error {
	q, err := i.shown(ctx, l, d.TS, d.Question)
	if errors.Is(err, ErrNotFound) {
		return refuse("This approval cannot be revoked any more.")
	}
	if err != nil {
		return err
	}
	// Before the read of the conversation, which can be long.
	member, why, err := i.cfg.Address.MayDecide(ctx, l, d.User, d.At, PermApprove)
	if err != nil {
		return err
	}
	if why != "" {
		return refuse(why)
	}
	answer, revoked, err := i.answersTo(ctx, l, q)
	if err != nil {
		return err
	}
	if answer == nil || postInfo(*answer, "decision") != DecisionApproved {
		return refuse("This question has no approval to revoke.")
	}
	if revoked != nil {
		i.show(ctx, l, d.TS, q, *answer, revoked)
		if postInfo(*revoked, "user") == d.User && revoked.TSMs == d.At.UnixMilli() {
			return nil // this click: only the reply of its append was lost
		}
		return refuse("Somebody has already revoked this approval.")
	}
	if !d.At.Before(windowEnd(q, *answer)) {
		i.show(ctx, l, d.TS, q, *answer, nil)
		return refuse("This approval has ended, so there is nothing to revoke.")
	}
	handle, err := i.handle(ctx, d.User, true)
	if err != nil {
		return err
	}
	p := decisionPost(q, d, handle, member)
	stored, err := i.append(ctx, l, p)
	if errors.Is(err, ErrKindNotAllowed) {
		return refuse(noteKindNotAllowed)
	}
	if err != nil {
		return fmt.Errorf("append to %s: %w", l.Conversation, err)
	}
	i.cfg.Observe.tell(l, ObsDecided)
	// The row waits in memory when the journal does not take it now.
	_ = i.record(ctx, l, JournalEntry{Type: EntryDecision, Conversation: l.Conversation, ConversationID: l.ConversationID, Channel: l.Channel, EventID: d.Question, TS: d.TS, Dir: DecisionRevoked, Position: unixMilli(windowEnd(q, *answer))})
	i.show(ctx, l, d.TS, q, *answer, &stored)
	return nil
}

// show makes the message of a question say what the conversation holds: who
// decided, who revoked it, and the button Revoke while the window is open.
// When Slack does not take it, or a window must still end, the message is
// shown again later (EndWindows).
func (i *Inbound) show(ctx context.Context, l Link, ts string, q, answer Post, revoked *Post) {
	m, ok := Render(q, l, i.cfg.State, MarkdownBlockBytes)
	if !ok {
		return
	}
	m.Buttons, m.NoApprove, m.Decision = "", false, decidedLine(answer)
	again := Reshow{Channel: l.Channel, TS: ts, Question: q.EventID}
	if revoked != nil {
		m.Decision += "\n" + decidedLine(*revoked) + " " + slackTime(time.UnixMilli(revoked.TSMs))
	} else if end := windowEnd(q, answer); i.clock.Now().Before(end) {
		m.Revoke, again.At = q.EventID, end
	}
	if err := i.slack.Update(ctx, ts, m); err != nil {
		again.Tries = i.cfg.State.reshowTries(l.Channel, ts) + 1
		again.At = i.clock.Now().Add(time.Duration(again.Tries) * time.Minute)
	}
	i.cfg.State.setReshow(again)
}

// maxReasonBytes cuts a reason in Slack: a section holds 3,000 characters. The
// whole reason is in the conversation.
const maxReasonBytes = 2000

// decidedLine says who decided, in mrkdwn.
func decidedLine(p Post) string {
	line := decisionWord(postInfo(p, "decision")) + " by <@" + CleanID(postInfo(p, "user")) + "> (" + EscapeSlack(postInfo(p, "member")) + ")"
	if reason := postInfo(p, keyReason); reason != "" {
		line += ": " + cutEscaped(EscapeSlack(QuietBroadcasts(UnmaskLinks(reason))), maxReasonBytes, "…")
	}
	return line
}

// slackTime shows a time in the time zone of each reader.
func slackTime(t time.Time) string {
	return fmt.Sprintf("<!date^%d^{date_short_pretty} at {time}|%s>", t.Unix(), t.UTC().Format("2006-01-02 15:04 UTC"))
}

// EndWindows shows the messages again whose approval ended, so that they lose
// the button Revoke, and the ones that Slack did not take before. A button
// that stays is only a courtesy that is late: a click on it does not count.
func (i *Inbound) EndWindows(ctx context.Context, l Link) error {
	due := i.cfg.State.dueReshows(l.Channel, i.clock.Now())
	if len(due) == 0 {
		return nil
	}
	lock := i.lockOf(l.Channel)
	lock.Lock()
	defer lock.Unlock()
	for _, r := range due {
		q, err := i.shown(ctx, l, r.TS, r.Question)
		if errors.Is(err, ErrNotFound) {
			i.cfg.State.dropReshow(r.Channel, r.TS)
			continue
		}
		if err != nil {
			return err
		}
		answer, revoked, err := i.answersTo(ctx, l, q)
		if err != nil {
			return err
		}
		if answer == nil {
			i.cfg.State.dropReshow(r.Channel, r.TS)
			continue
		}
		i.show(ctx, l, r.TS, q, *answer, revoked)
	}
	return nil
}
