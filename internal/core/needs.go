package core

import "strings"

// This file is the "needs" of a question (SPEC-0007 §1 and §3): an agent
// that asks for a merge, a release or a delete writes content.needs, and
// only a click of a person who has that permission counts.

// keyNeeds is the key of content (on a question) and of content.slack (on
// an answer).
const keyNeeds = "needs"

// keyUnreadable marks a row whose content the adapter could not read: it may
// have held a needs, so it is never a usual approval.
const keyUnreadable = "unreadable"

// needsPerms are the words that content.needs may hold, by exact spelling.
var needsPerms = map[string]string{PermMerge: "Merge", PermRelease: "Release", PermDelete: "Delete"}

// NeedsLabel answers the name of a needs for people ("Merge"), or "".
func NeedsLabel(needs string) string { return needsPerms[needs] }

// ApprovalNeeds reads what a question needs, from the row as it is stored.
// needs is "" for a usual question. ok is false when the question has a
// needs that statefs does not know, or whose content cannot be read: such a
// question is never a usual approval (fail closed). A needs is known only
// when it is a string with exactly the words merge, release or delete: no
// other letter case, no space, no other type, no list.
//
// The kind of a post.ask_… question says what it needs (askkind.go).
func ApprovalNeeds(p Post) (needs string, ok bool) {
	if unreadable, _ := p.Content[keyUnreadable].(bool); unreadable {
		return "", false
	}
	// A key that is "needs" in all but letter case or spaces is a needs that
	// was misspelled: the question is unknown, never a usual one.
	for k := range p.Content {
		if k != keyNeeds && strings.EqualFold(strings.TrimSpace(k), keyNeeds) {
			return "", false
		}
	}
	v, present := p.Content[keyNeeds]
	s, isString := v.(string)
	if present && (!isString || needsPerms[s] == "") {
		return "", false
	}
	if IsAskKind(p.Kind) {
		return askNeeds(p.Kind, s, present)
	}
	return s, true
}
