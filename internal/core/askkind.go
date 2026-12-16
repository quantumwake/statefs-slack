package core

import "strings"

// This file is the question whose kind says what it asks for (SPEC-0008
// §3): post.ask_merge needs the same permission as a post.question with the
// tag approve and content.needs "merge". Both forms are read. The answer
// does not change yet (SPEC-0008 §9, step 2).

const kindQuestion = "post.question"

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
