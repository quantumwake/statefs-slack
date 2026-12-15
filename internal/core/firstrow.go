package core

import (
	"context"
	"fmt"
)

// ScanBack is how many rows before a question are read to find an earlier
// row with the same event id. It is the bound of the check that a
// restarted worker makes, because it keeps no memory of older rows.
const ScanBack = 5000

// IsFirstRow tells if p is the first row of the conversation with its event
// id. A writer chooses the event id of its own post, and nothing refuses a
// second row with the same id, so a question that shares its id with an
// earlier row must never get buttons, and a click on it never counts.
//
// The state knows the rows that the out loop read since the worker started,
// and the messages of the journal. For the rest (a row that was never
// shown, or older than the journal's memory) the function reads at most
// ScanBack rows before p. A duplicate more than ScanBack rows after the
// first one, in a worker that was restarted in between, is not found: the
// writer would have to add that many rows first.
func IsFirstRow(ctx context.Context, conv Conversations, state *State, l Link, p Post) (bool, error) {
	if p.EventID == "" {
		return false, nil
	}
	if at, ok := state.FirstSeen(l.Conversation, p.EventID); ok && at < p.Position {
		return false, nil
	}
	from := max(0, p.Position-ScanBack)
	for from < p.Position {
		posts, err := conv.Scan(ctx, l.ConversationID, from, int(min(p.Position-from, 500)))
		if err != nil {
			return false, fmt.Errorf("read the rows before %d in %s: %w", p.Position, l.Conversation, err)
		}
		if len(posts) == 0 {
			break
		}
		for _, q := range posts {
			if q.Position >= p.Position {
				return true, nil
			}
			if q.EventID == p.EventID {
				return false, nil
			}
			from = q.Position + 1
		}
	}
	return true, nil
}
