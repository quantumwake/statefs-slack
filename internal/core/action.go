package core

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// This file is the action of a question (SPEC-0010): an agent that asks for a
// merge, a release or a delete names exactly what it will do, in
// content.action. Slack shows it, the person approves that and nothing else,
// and parley runs that and nothing else.

// keyAction is the key of content (on a question) and of content.slack (on
// its decision).
const keyAction = "action"

// Action is what an agent asks to do.
type Action struct {
	Kind   string // PermMerge, PermRelease or PermDelete
	Repo   string // owner/name
	PR     int64
	Head   string // the full commit
	Tag    string
	Target string
	// stored is the action as the question holds it. The decision carries
	// this copy: parley compares the two.
	stored map[string]any
}

var (
	reRepo = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	reHead = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	reTag  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./+-]{0,99}$`)
)

// maxTarget bounds the target of an action, in characters: the person reads
// all of it.
const maxTarget = 200

// Why an action cannot be approved, for people.
const (
	noActionNamed = "No action named"
	badAction     = "The action cannot be read"
)

// ActionOf reads the action of a question that needs the permission needs.
// why is "" when it can be approved, else it says why not. It is strict: a
// value that Slack would not show, or a key that this version does not know,
// is an action that nobody can approve, because the person would approve
// something that they did not see.
func ActionOf(p Post, needs string) (a Action, why string) {
	v, has := p.Content[keyAction]
	if text, isText := v.(string); isText && strings.TrimSpace(text) != "" {
		// A sealed row can give a nested object as the text of its JSON.
		var m map[string]any
		if json.Unmarshal([]byte(text), &m) != nil {
			return Action{}, badAction
		}
		v = m
	}
	if !has || v == nil || v == "" {
		return Action{}, noActionNamed
	}
	stored, ok := v.(map[string]any)
	if !ok {
		return Action{}, badAction
	}
	if len(stored) == 0 {
		return Action{}, noActionNamed
	}
	a, ok = readAction(stored)
	if !ok || a.Kind != needs || !a.complete() {
		return Action{}, badAction
	}
	return a, ""
}

// readAction reads the fields. ok is false for a key or a value that is not
// known.
func readAction(stored map[string]any) (a Action, ok bool) {
	a.stored = maps.Clone(stored)
	words := map[string]*string{"kind": &a.Kind, "repo": &a.Repo, "head": &a.Head, "tag": &a.Tag, "target": &a.Target}
	for k, v := range stored {
		if k == "pr" {
			if a.PR, ok = wholeNumber(v); !ok {
				return Action{}, false
			}
			continue
		}
		field, known := words[k]
		s, isText := v.(string)
		if !known || (!isText && v != nil) {
			return Action{}, false
		}
		*field = s
	}
	fits := func(s string, re *regexp.Regexp) bool { return s == "" || re.MatchString(s) }
	return a, fits(a.Repo, reRepo) && fits(a.Head, reHead) && fits(a.Tag, reTag) && plainTarget(a.Target) && a.PR >= 0
}

// complete tells if the action names all that its kind needs.
func (a Action) complete() bool {
	switch a.Kind {
	case PermMerge:
		return a.Repo != "" && a.PR > 0 && a.Head != ""
	case PermRelease:
		return a.Repo != "" && a.Tag != "" && a.Head != ""
	case PermDelete:
		return a.Target != ""
	}
	return false
}

// plainTarget tells if a person reads all of a target as it is: no control
// or invisible character, no backtick (it ends the code style), and not long.
func plainTarget(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxTarget || s != strings.TrimSpace(s) {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r == '`' || !unicode.IsPrint(r) })
}

// wholeNumber reads a whole number of a content (JSON gives a float64).
func wholeNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case nil:
		return 0, true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), n == float64(int64(n))
	}
	return 0, false
}

// line says what the action does, in mrkdwn. statefs writes it, from values
// that have no markup. The address of the pull request is made here, never
// taken from the agent.
func (a Action) line() string {
	code := func(s string) string { return "`" + EscapeSlack(s) + "`" }
	var parts []string
	repo := ""
	if a.Repo != "" {
		repo = "<https://github.com/" + a.Repo + "|" + a.Repo + ">"
	}
	if a.PR > 0 && a.Repo != "" {
		n := strconv.FormatInt(a.PR, 10)
		repo = "<https://github.com/" + a.Repo + "/pull/" + n + "|" + a.Repo + " #" + n + ">"
	}
	if a.Tag != "" {
		parts = append(parts, "tag "+code(a.Tag))
	}
	if a.Target != "" {
		parts = append(parts, code(a.Target))
	}
	if repo != "" {
		parts = append(parts, repo)
	}
	if a.Head != "" {
		parts = append(parts, "commit "+code(a.Head[:10]))
	}
	return "*" + NeedsLabel(a.Kind) + ":* " + strings.Join(parts, " · ")
}

// actionLine is what Slack shows about the action of a question, and if the
// question can be approved. A usual question has no line.
func actionLine(p Post) (line string, approvable bool) {
	needs, known := ApprovalNeeds(p)
	if !known || needs == "" {
		return "", known
	}
	a, why := ActionOf(p, needs)
	if why != "" {
		return "*" + why + ".* Nobody can approve this question. Ask the agent to ask again, and to name the action.", false
	}
	return a.line(), true
}

// ActionWindow is how long an approval for this needs lasts, and so how long
// a person can revoke it. 0 is a usual approval: parley runs nothing with it,
// so there is nothing to revoke.
func ActionWindow(needs string) time.Duration {
	switch needs {
	case PermMerge:
		return time.Hour
	case PermRelease, PermDelete:
		return 15 * time.Minute
	}
	return 0
}

// maxActionWindow is the longest ActionWindow.
func maxActionWindow() time.Duration {
	return slices.Max([]time.Duration{ActionWindow(PermMerge), ActionWindow(PermRelease), ActionWindow(PermDelete)})
}
