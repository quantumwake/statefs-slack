package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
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
	reRepo = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}/\.?[A-Za-z0-9_-][A-Za-z0-9_.-]{0,98}$`)
	reHead = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	reTag  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./+-]{0,99}$`)
	// A target is at most 200 characters of plain ASCII, so a person reads
	// exactly what is stored: no letter that looks like another one, and no
	// hidden character. A backtick would end the code style of Slack.
	reTarget = regexp.MustCompile("^[!-_a-~]([ -_a-~]{0,198}[!-_a-~])?$")
)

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
	if a, ok = readAction(stored, needs); !ok {
		return Action{}, badAction
	}
	return a, ""
}

// actionFields are the fields of each kind of action, beside kind. The value
// tells if the kind needs the field.
var actionFields = map[string]map[string]bool{
	PermMerge:   {"repo": true, "pr": true, "head": true},
	PermRelease: {"repo": true, "tag": true, "head": true},
	PermDelete:  {"target": true, "repo": false},
}

// readAction reads an action of one kind. ok is false unless it has each
// field that the kind needs, and no other field, each in its right form.
func readAction(stored map[string]any, kind string) (a Action, ok bool) {
	a = Action{Kind: kind, stored: maps.Clone(stored)}
	fields := actionFields[kind]
	for name, needed := range fields {
		if _, has := stored[name]; needed && !has {
			return Action{}, false
		}
	}
	for name, v := range stored {
		text, _ := v.(string)
		switch _, known := fields[name]; {
		case name == "kind":
			ok = text == kind
		case !known:
			ok = false
		case name == "pr":
			a.PR, ok = wholeNumber(v)
		case name == "repo":
			a.Repo, ok = text, reRepo.MatchString(text)
		case name == "head":
			a.Head, ok = text, reHead.MatchString(text)
		case name == "tag":
			a.Tag, ok = text, reTag.MatchString(text)
		case name == "target":
			a.Target, ok = text, reTarget.MatchString(text)
		}
		if !ok {
			return Action{}, false
		}
	}
	return a, stored["kind"] == kind
}

// wholeNumber reads a whole number above 0 of a content.
func wholeNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, n > 0
	case float64:
		return int64(n), n > 0 && n == float64(int64(n))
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

// shownMark is a short mark of what Slack shows about an action. The button
// Approve carries it, so the gateway knows what the message of a click showed.
// A message of a version that showed no action has no mark.
func shownMark(line string) string {
	if line == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:8])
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
