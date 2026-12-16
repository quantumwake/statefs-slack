package core

import "strings"

// This file is the question whose kind says what it asks for (SPEC-0008
// §3): post.ask_merge needs the same permission as a post.question with the
// tag approve and content.needs "merge". Both forms are read, and each is
// answered in its own form: an agent that asks in the old form can run a
// parley that does not show a post.decision.

// The kinds of the rows that the bridge writes, and of the old question.
const (
	kindQuestion = "post.question"
	kindComment  = "post.comment"  // a message
	kindInstruct = "post.instruct" // a message to an agent, from a person with Instruct
	kindDecision = "post.decision" // the answer to a post.ask_... question
	kindAnswer   = "post.answer"   // the answer to an old question
	kindStatus   = "post.status"   // a withdrawal
)

// keyQuestionKind is content.slack.question_kind: the kind of the question
// that a post.decision answers. It says what the question needed.
const keyQuestionKind = "question_kind"

// BridgeKinds are the kinds that the seat of the bridge writes: what its
// grant needs on a conversation with kind rules (SPEC-0008 §5).
func BridgeKinds() []string {
	return []string{kindComment, kindStatus, kindInstruct, kindDecision, kindAnswer}
}

// PermKinds are the kinds that a permission of a link needs on a
// conversation with kind rules: the question of the agent, if there is one,
// and what the bridge writes.
func PermKinds(perm string) []string {
	switch perm {
	case PermTalk:
		return []string{kindComment}
	case PermInstruct:
		return []string{kindInstruct}
	case PermApprove:
		return []string{"post.ask_approval", kindDecision}
	}
	for kind, needs := range askKinds {
		if needs == perm {
			return []string{kind, kindDecision}
		}
	}
	return nil
}

// askPrefix starts the kind of each question that a person answers with a
// button. A kind with this prefix that is not in askKinds is shown with no
// buttons: the gateway does not guess which permission it needs.
const askPrefix = "post.ask_"

// askKinds is what each question kind needs, as content.needs names it. ""
// is a usual approval.
var askKinds = map[string]string{
	"post.ask_approval": "",
	"post.ask_merge":    PermMerge,
	"post.ask_release":  PermRelease,
	"post.ask_delete":   PermDelete,
}

// IsAskKind tells if the kind itself asks for a decision, also a kind that
// this version does not know.
func IsAskKind(kind string) bool { return strings.HasPrefix(kind, askPrefix) }

// IsQuestionKind tells if a post of this kind can ask for an approval.
func IsQuestionKind(kind string) bool { return kind == kindQuestion || IsAskKind(kind) }

// askNeeds answers what a question of an ask kind needs. contentNeeds is the
// content.needs of the same row, if it has one. A row that says two
// different things is never answered.
func askNeeds(kind, contentNeeds string, hasContentNeeds bool) (needs string, ok bool) {
	needs, ok = askKinds[kind]
	if !ok || (hasContentNeeds && contentNeeds != needs) {
		return "", false
	}
	return needs, true
}
