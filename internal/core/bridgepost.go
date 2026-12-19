package core

import (
	"fmt"
	"strings"
	"time"
)

// CheckBridgePost answers why the bridge must not write a post, or nil
// (S4, SPEC §4.5 and SPEC-0005 §3). A post the bridge writes is from
// outside the tenant: its participant is "slack:…", its tags hold bridge
// and slack, and it has no cc and no thread, because parley would wake an
// agent by them.
//
// It has a to, or a to and a reply_to, only when it carries the connected
// member who wrote it (content.slack.member), and never on a post.status
// (a withdrawal). A decision (content.slack.decision, SPEC-0006) is a
// post.decision that names the kind of the question it decides
// (content.slack.question_kind, SPEC-0008 §5), or a post.answer to an old
// question, and nothing else is one.
//
// A needs (content.slack.needs, SPEC-0007 §1) is the permission that an old
// question needed: merge, release or delete, and only on a post.answer.
//
// A right (content.slack.right, SPEC-0007 §2) is "talk", or "instruct" on a
// post.instruct and only there. It goes only on a post that is addressed and
// carries the member, and never on a decision: a click is not an
// instruction.
//
// The to is the full session id of one agent: not a handle or a short id,
// which can each wake several sessions, and not a word such as everyone. A
// reply_to with no to is refused: it wakes the parent's author by itself.
//
// The statefs adapter's Append calls it, so a bug in Translate or in
// Addresser cannot post a row that breaks the rule. The core fake calls it
// too, so the two keep one contract.
func CheckBridgePost(p Post) error {
	if err := checkRight(p); err != nil {
		return err
	}
	if err := checkNeeds(p); err != nil {
		return err
	}
	decides := p.Kind == kindDecision || p.Kind == kindAnswer
	switch {
	case len(p.CC) > 0:
		return fmt.Errorf("%w: it has cc", ErrBadPost)
	case p.Thread != "":
		return fmt.Errorf("%w: it has thread, which can wake the parent's author", ErrBadPost)
	case !strings.HasPrefix(p.Participant, "slack:"):
		return fmt.Errorf("%w: participant %q does not start with slack:", ErrBadPost, p.Participant)
	case !p.HasTag(TagBridge) || !p.HasTag(TagSlack):
		return fmt.Errorf("%w: the tags lack bridge and slack", ErrBadPost)
	case (postInfo(p, "decision") != "") != decides:
		return fmt.Errorf("%w: a %s with the decision %q", ErrBadPost, p.Kind, postInfo(p, "decision"))
	case !validQuestionKind(p):
		return fmt.Errorf("%w: a post.decision names the kind of its question, and no other post does", ErrBadPost)
	case decides && !validDecision(p):
		return fmt.Errorf("%w: a decision is approved, refused or revoked, at the time of its row, for the action of its question", ErrBadPost)
	case decides && !validPosition(p):
		return fmt.Errorf("%w: a decision names the position of its question", ErrBadPost)
	case decides && (p.To == "" || p.ReplyTo == "" || p.ReplyTo != postInfo(p, "question")):
		return fmt.Errorf("%w: a decision answers one question of one agent", ErrBadPost)
	case p.To == "" && p.ReplyTo == "":
		return nil
	case p.To == "":
		return fmt.Errorf("%w: it has reply_to and no to, which can wake the parent's author", ErrBadPost)
	case p.Kind != kindComment && p.Kind != kindInstruct && !decides:
		return fmt.Errorf("%w: a %s is never addressed", ErrBadPost, p.Kind)
	case postInfo(p, "member") == "":
		return fmt.Errorf("%w: it is addressed, and carries no connected member", ErrBadPost)
	case !IsSessionID(p.To):
		return fmt.Errorf("%w: to is not the full session id of one agent", ErrBadPost)
	}
	return nil
}

// checkRight answers why the right of a post is wrong, or nil. A post with
// no right is fine here.
func checkRight(p Post) error {
	info, _ := p.Content["slack"].(map[string]any)
	v, has := info["right"]
	right, _ := v.(string)
	if (p.Kind == kindInstruct) != (right == RightInstruct) {
		return fmt.Errorf("%w: a %s with the right %q", ErrBadPost, p.Kind, right)
	}
	if !has {
		return nil
	}
	switch {
	case right != RightTalk && right != RightInstruct:
		return fmt.Errorf("%w: the right is talk or instruct", ErrBadPost)
	case p.Kind == kindAnswer || p.Kind == kindDecision || postInfo(p, "decision") != "":
		return fmt.Errorf("%w: a decision never carries a right", ErrBadPost)
	case postInfo(p, "member") == "":
		return fmt.Errorf("%w: a right goes with the connected member", ErrBadPost)
	case p.To == "":
		return fmt.Errorf("%w: only an addressed post carries a right", ErrBadPost)
	}
	return nil
}

// validQuestionKind tells if content.slack.question_kind is right: an ask
// kind that the bridge knows on a post.decision, and nothing on any other
// post.
func validQuestionKind(p Post) bool {
	info, _ := p.Content["slack"].(map[string]any)
	v, has := info[keyQuestionKind]
	if p.Kind != kindDecision {
		return !has
	}
	kind, _ := v.(string)
	_, known := askKinds[kind]
	return known
}

// validDecision tells if the words of a decision fit together (SPEC-0010): a
// word that is known, the time of the row, a reason only on a refusal, and an
// action of the kind that the question needs. An approval of a merge, a
// release or a delete always names its action.
func validDecision(p Post) bool {
	info, _ := p.Content["slack"].(map[string]any)
	decided := postInfo(p, "decision")
	if decided != DecisionApproved && decided != DecisionRefused && decided != DecisionRevoked {
		return false
	}
	if info[keyDecidedAt] != time.UnixMilli(p.TSMs).UTC().Format(decidedAtForm) {
		return false
	}
	if reason, has := info[keyReason]; has && (decided != DecisionRefused || postInfo(p, keyReason) == "" || reason != postInfo(p, keyReason)) {
		return false
	}
	needs := postInfo(p, keyNeeds)
	if p.Kind == kindDecision {
		needs = askKinds[postInfo(p, keyQuestionKind)]
	}
	if _, has := info[keyAction]; !has {
		return needs == "" || decided != DecisionApproved
	}
	_, why := ActionOf(Post{Content: map[string]any{keyAction: info[keyAction]}}, needs)
	return why == ""
}

// validPosition tells if a decision has content.slack.position: a whole
// number of 0 or more (a number from JSON is a float64).
func validPosition(p Post) bool {
	info, _ := p.Content["slack"].(map[string]any)
	switch v := info["position"].(type) {
	case int:
		return v >= 0
	case int64:
		return v >= 0
	case float64:
		return v >= 0 && v == float64(int64(v))
	}
	return false
}

// checkNeeds answers why the needs of a post is wrong, or nil. content.slack
// holds a needs only on the answer to an old question, and only the name of
// a permission that a question can need.
func checkNeeds(p Post) error {
	info, _ := p.Content["slack"].(map[string]any)
	v, has := info[keyNeeds]
	if !has {
		return nil
	}
	s, _ := v.(string)
	switch {
	case needsPerms[s] == "":
		return fmt.Errorf("%w: needs is merge, release or delete", ErrBadPost)
	case p.Kind != kindAnswer || postInfo(p, "decision") == "":
		return fmt.Errorf("%w: only the answer to an old question carries a needs", ErrBadPost)
	}
	return nil
}

// postInfo answers a word of content.slack: the connected member, or the
// decision and its question.
func postInfo(p Post, key string) string {
	info, _ := p.Content["slack"].(map[string]any)
	v, _ := info[key].(string)
	return v
}

// IsSessionID tells if s is a full session id as agent hosts make them: a
// lower-case UUID (8-4-4-4-12). The bridge addresses nothing else. A
// writer picks the session_id of its own post, so a post could carry
// another agent's handle there, or "everyone"; neither has this shape.
func IsSessionID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
