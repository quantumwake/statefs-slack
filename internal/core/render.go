package core

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Tags the bridge writes and reads (SPEC §4.2, §4.3).
const (
	TagBridge   = "bridge"
	TagSlack    = "slack"
	TagExternal = "external"
	TagNoSlack  = "no-slack"
)

// SourceBridge is the source of every post the bridge writes.
const SourceBridge = "statefs-slack"

// TalkKinds are the post kinds that go out by default (SPEC §4.2 step 4).
var TalkKinds = []string{
	"post.question", "post.answer", "post.comment", "post.report", "post.artifact", "post.status",
}

// WorkKinds are operational orders: a link takes them only when it opts in.
var WorkKinds = []string{
	"post.request", "post.claim", "post.move", "post.close", "post.objective", "post.assessment",
}

// LeftOutKinds are the post kinds of parley that no link can take, each with
// the reason. A test fails when parley has a kind that is in none of the
// three lists: without it, a new kind would stay out of Slack unseen.
var LeftOutKinds = map[string]string{
	kindDecision: "only a Slack gateway writes it, for a click that Slack shows already; one from another writer is not a decision",
	kindInstruct: "only a Slack gateway writes it, for a message that is in Slack already; one from another writer is not an instruction",
}

// IsPostKind tells if kind is the kind of a post that a link can take. An ask
// kind is one, also when this version does not know it: the person must see
// that an agent asks. Agent logs, meta rows and catalog rows are not posts,
// and never leave.
func IsPostKind(kind string) bool {
	return slices.Contains(TalkKinds, kind) || slices.Contains(WorkKinds, kind) || IsAskKind(kind)
}

// Limits of the Slack messages (SPEC §4.2).
const (
	// FallbackBytes is the size of the plain text that goes with a
	// message, and that a message Slack refused is sent again as.
	FallbackBytes = 3000
	// MarkdownBlockBytes is the default cut of a body: a markdown block
	// holds 12,000 characters, together with the others of its message.
	MarkdownBlockBytes = 11000
)

const (
	iconAgent  = ":robot_face:"
	iconPerson = ":bust_in_silhouette:"
)

// Render turns a post into the Slack message that shows it, for the
// channel of link l. It answers false when the post stays out of Slack:
// it is not a post, or it carries the tag no-slack. The echo rule (the
// bridge's own rows) needs the bridge's identity, so Outbound applies it.
//
// maxBytes cuts the body, on a rune boundary, with a note that names the
// event. A post that replies to a post that the journal paired with a
// Slack message goes into that message's thread.
func Render(p Post, l Link, pairs PairLookup, maxBytes int) (OutMessage, bool) {
	if !IsPostKind(p.Kind) || p.HasTag(TagNoSlack) {
		return OutMessage{}, false
	}

	note := "… (cut: the full post is in the conversation, event `" + p.EventID + "`)"
	body := EscapeSlack(QuietBroadcasts(UnmaskLinks(strings.TrimSpace(p.Text))))
	if body == "" {
		body = "_(no text)_"
	}
	whole := body
	body = cutEscaped(body, maxBytes, note)

	// The line of what the question needs comes first, before any text of
	// the client, so the client can neither forge it nor push it down.
	approval := IsApprovalQuestion(p) && whole == body && strings.TrimSpace(p.Text) != ""
	ctx := EscapeSlack(contextLine(p))
	if line := needsLine(p); approval && line != "" {
		ctx = line + " · " + ctx
	}
	thread := threadOf(p, l, pairs)
	if thread == "" && p.ReplyTo != "" && p.ReplyTo != p.EventID {
		ctx += " · " + noteNoParent
	}
	m := OutMessage{
		Channel:   l.Channel,
		ThreadTS:  thread,
		Username:  username(p),
		IconEmoji: iconPerson,
		Context:   ctx,
		Markdown:  body,
		Fallback:  cutEscaped(ctx+"\n"+body, FallbackBytes, note),
	}
	if p.Role == "assistant" {
		m.IconEmoji = iconAgent
	}
	// Nobody approves a question that they cannot read to its end.
	if approval {
		m = approvalButtons(m, p)
		if m.Action != "" {
			m.Fallback = cutEscaped(ctx+"\n"+m.Action+"\n"+body, FallbackBytes, note)
		}
	}
	return m, true
}

// noteNoParent is for a reply whose parent has no pair: the link did not carry
// it, it is from before the link, its pair is too old, or it was held back
// (no-slack, a secret). The reply stands alone in the channel, and the reader
// must know that something came before it. It does not say which, nor why it is
// not here: the parent can be a post that must not show, and an old parent can
// be further up in the channel.
const noteNoParent = "reply to an earlier post"

// needsLine says what a question needs, in the words of statefs. A usual
// question has no line. A needs that statefs does not know is said too: it
// has no buttons.
func needsLine(p Post) string {
	needs, known := ApprovalNeeds(p)
	switch {
	case !known:
		return "No buttons: this question asks for something that statefs does not know"
	case needs == "":
		return ""
	}
	return "Needs: " + NeedsLabel(needs)
}

// approvalButtons gives a question its buttons. A needs that statefs does
// not know leaves the question with no buttons: it must never look like a
// usual approval.
func approvalButtons(m OutMessage, p Post) OutMessage {
	if _, known := ApprovalNeeds(p); !known {
		return m
	}
	m.Buttons = p.EventID
	line, approvable := actionLine(p)
	m.Action, m.NoApprove, m.Shown = line, !approvable, shownMark(line)
	// The name is what the agent says of itself. The stamp is the
	// account that it really wrote with.
	if p.By != "" {
		m.Context += " · account `" + EscapeSlack(strings.ReplaceAll(p.By, "`", "")) + "`"
	}
	return m
}

// username is the name the message shows: the speaker, written as
// parley writes it (speakerOf in parley's pkg/plugin/shared.go), so a
// post reads the same in Slack as in parley: "participant
// (identity#session)", where session is the first 8 characters of the
// client session. The identity is the one the row names, else the
// member's writer stamp. The bridge's own name never shows: Slack marks
// every message an app posts with its APP badge, and that badge is what
// tells a reader the message came through the app.
//
// The name is cleaned to letters, digits, spaces and -_.#(), and cut to
// MaxUsernameBytes, so it carries no Slack markup.
func username(p Post) string {
	name := cleanUsername(Speaker(p))
	if name == "" {
		return "statefs"
	}
	return name
}

// MaxUsernameBytes bounds the name Slack shows (Slack's own limit is 80
// characters).
const MaxUsernameBytes = 80

// Speaker is parley's speakerOf: "participant (identity#session8)",
// with each part left out when it is empty.
func Speaker(p Post) string {
	who := p.Identity
	if who == "" {
		who = p.By
	}
	if who != "" && p.Session != "" {
		who += "#" + shortSession(p.Session)
	}
	switch {
	case p.Participant != "" && who != "":
		return p.Participant + " (" + who + ")"
	case p.Participant != "":
		return p.Participant
	}
	return who
}

// shortSession is parley's: the first 8 characters of a session id.
func shortSession(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// cleanUsername keeps letters, digits, spaces and -_.#(), and cuts to
// MaxUsernameBytes.
func cleanUsername(s string) string {
	var b strings.Builder
	for _, r := range s {
		ok := unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" -_.#()", r)
		if !ok {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > MaxUsernameBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// EscapeSlack escapes the three characters that Slack reads as markup
// (&, < and >), as Slack's formatting rules ask. Without it, the text of
// a post could command the channel: <!channel> pings everyone,
// <@U…> pings a person, and <https://evil|Docs> shows one address and
// opens another. The post's author, or whoever talked an agent into
// writing it, must be able to do none of that.
func EscapeSlack(s string) string {
	return slackEscaper.Replace(s)
}

var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// UnmaskLinks writes every Markdown link of a body as plain text, the way
// FlattenText writes a Slack link that comes in: [label](url) and
// ![alt](url) become "label (url)", so a reader sees the address a link
// opens. The body goes out as a Slack markdown block, which reads
// Markdown: without this, [https://statefs.io/login](https://evil.example)
// would show one address and open another.
//
// Labels may hold brackets and addresses may hold parentheses, so the
// pairs are matched by depth; a link inside a link is undone one level a
// pass. Two backstops follow, for anything the passes did not undo: "]("
// becomes "] (", which no Markdown reads as a link, and a link definition
// ("[ref]: url", which reference-style links need) loses its brackets, so
// no [label][ref] or [ref] can become a link. Text in a code span is
// rewritten too; it only changes how the text reads.
func UnmaskLinks(s string) string {
	for range maxLinkDepth {
		var changed bool
		if s, changed = unmaskOnce(s); !changed {
			break
		}
	}
	s = strings.ReplaceAll(s, "](", "] (")
	s = reLinkDef.ReplaceAllString(s, "${1}${2}:")
	return strings.ReplaceAll(s, "]:", "] :")
}

// maxLinkDepth bounds the passes of UnmaskLinks; the backstops handle a
// deeper nest.
const maxLinkDepth = 8

// reLinkDef is a link reference definition at the start of a line:
// "[ref]: url", with up to three spaces before it.
var reLinkDef = regexp.MustCompile(`(?m)^( {0,3})\[((?:\\.|[^\]\\\n])*)\]:`)

// unmaskOnce rewrites the outermost inline links and images of s, and
// tells if it found one.
func unmaskOnce(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	changed := false
	for i := 0; i < len(s); {
		label, dest, end, ok := "", "", 0, false
		if s[i] == '[' {
			label, dest, end, ok = inlineLink(s, i)
		}
		if !ok {
			out = append(out, s[i])
			i++
			continue
		}
		if n := len(out); n > 0 && out[n-1] == '!' { // an image: ![alt](url)
			out = out[:n-1]
		}
		if label = strings.TrimSpace(label); label != "" {
			out = append(out, label+" "...)
		}
		out = append(out, "("+dest+")"...)
		i, changed = end, true
	}
	return string(out), changed
}

// inlineLink reads the link that starts at s[open] == '[': its label, the
// address (the first word of the parentheses; a title after it is
// dropped), and the index after the closing parenthesis.
func inlineLink(s string, open int) (label, dest string, end int, ok bool) {
	closeLabel := matching(s, open, '[', ']')
	if closeLabel < 0 || closeLabel+1 >= len(s) || s[closeLabel+1] != '(' {
		return "", "", 0, false
	}
	closeDest := matching(s, closeLabel+1, '(', ')')
	if closeDest < 0 {
		return "", "", 0, false
	}
	inner := strings.TrimSpace(s[closeLabel+2 : closeDest])
	if f := strings.Fields(inner); len(f) > 0 {
		dest = f[0]
	}
	return s[open+1 : closeLabel], dest, closeDest + 1, true
}

// matching answers the index of the bracket that closes the one at
// s[at], or -1. A line break ends the search: a link is on one line.
func matching(s string, at int, open, close byte) int {
	depth := 0
	for i := at; i < len(s); i++ {
		switch s[i] {
		case open:
			depth++
		case close:
			if depth--; depth == 0 {
				return i
			}
		case '\n':
			return -1
		}
	}
	return -1
}

// QuietBroadcasts puts a zero-width joiner after the @ of a bare
// @channel, @here or @everyone, so a Slack markdown block shows the word
// and pings nobody. A word that only starts so (@channels) or an address
// (ops@here.example) is left alone.
func QuietBroadcasts(s string) string {
	return reBroadcast.ReplaceAllString(s, "${1}@\u200d${2}")
}

var reBroadcast = regexp.MustCompile(`(?i)(^|[^\w@.])@(channel|here|everyone)\b`)

// cutEscaped is cutBytes for escaped text: it never leaves half an
// entity (&am…) at the cut.
func cutEscaped(s string, max int, note string) string {
	if len(s) <= max {
		return s
	}
	cut := cutBytes(s, max, "")
	if i := strings.LastIndexByte(cut, '&'); i >= 0 && !strings.Contains(cut[i:], ";") {
		cut = cut[:i]
	}
	return cut + note
}

// MaxContextFieldBytes bounds each text of a client in the context line.
const MaxContextFieldBytes = 60

// clientText makes a text of a client safe for the context line: one line,
// and short. A client cannot forge a line of statefs with it, nor push one
// down.
func clientText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	return cutBytes(strings.TrimSpace(s), MaxContextFieldBytes, "…")
}

// contextLine is the small label above the body: the kind, the stage or
// the outcome of a work post, and who the post is for.
func contextLine(p Post) string {
	line := clientText(strings.TrimPrefix(p.Kind, "post."))
	if _, known := askKinds[p.Kind]; known {
		line = "question" // the needs line says what it asks for
	}
	for _, key := range []string{"stage", "outcome"} {
		if v, ok := p.Content[key].(string); ok && v != "" {
			line += ": " + clientText(v)
		}
	}
	switch p.To {
	case "":
	case "*":
		line += " → @everyone"
	default:
		line += " → @" + clientText(p.To)
	}
	return line
}

// threadOf answers the Slack thread that the post goes into: the one of
// the post it replies to, else the one of its thread root, else none.
func threadOf(p Post, l Link, pairs PairLookup) string {
	for _, id := range []string{p.ReplyTo, p.Thread} {
		if id == "" || id == p.EventID {
			continue
		}
		channel, ts, ok := pairs.Root(id)
		if ok && channel == l.Channel {
			return ts
		}
	}
	return ""
}

// IsOwnRow tells if the bridge wrote the post: the writer stamp is the
// bridge's identity and the tags hold slack (G4). A member that has
// tickets off stamps nothing, so a row with no stamp counts when its
// source is the bridge's.
func IsOwnRow(p Post, bridgeIdentity string) bool {
	if !p.HasTag(TagSlack) {
		return false
	}
	if p.By == "" {
		return p.Source == SourceBridge
	}
	return bridgeIdentity != "" && p.By == bridgeIdentity
}
