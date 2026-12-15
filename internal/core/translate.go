package core

import (
	"regexp"
	"strings"
)

// Translate turns a Slack message into the post that carries it into the
// conversation of link l (SPEC §4.3). handle is the author's name as
// Slack shows it. The post is a comment from the participant
// "slack:<user id>", tagged bridge, slack and external. A display name is
// chosen by the user, so it could copy a seat's handle; the id cannot,
// and the cleaned name is only in content.slack.name.
//
// The post has no to, no cc, no reply_to and no thread (G6, S4): parley
// makes an unaddressed reply the turn of the parent's author. Only an
// Address that Addresser found adds to and reply_to (SPEC-0005 §3). A
// message in a thread whose root the journal paired with a post names
// that post in content.slack.in_reply_to, and the root's thread in
// content.slack.thread. maxBytes cuts the text on a rune boundary.
func Translate(m Message, l Link, handle string, pairs PairLookup, maxBytes int) Post {
	id := EventID(m.Team, m.Channel, m.TS)

	who := CleanID(m.User)
	if who == "" {
		who = "unknown"
	}

	text := FlattenText(m.Text)
	for _, f := range m.Files {
		if text != "" {
			text += "\n"
		}
		text += "(file not mirrored: `" + f + "`)"
	}
	text = cutBytes(text, maxBytes, "… (cut: the full message is in Slack: "+m.Permalink+")")

	info := map[string]any{
		"team": m.Team, "channel": m.Channel, "ts": m.TS, "user": m.User, "permalink": m.Permalink,
	}
	if name := CleanHandle(handle); name != "" {
		info["name"] = name
	}
	if root, ok := replyRoot(m, pairs); ok {
		info["in_reply_to"] = root.EventID
		info["thread"] = root.Thread
		if root.Thread == "" {
			info["thread"] = root.EventID
		}
	}

	return Post{
		EventID:     id,
		Kind:        "post.comment",
		Role:        "user",
		Source:      SourceBridge,
		Participant: SlackParticipant(handle, who),
		Identity:    "slack:" + who,
		Tags:        []string{TagBridge, TagSlack, TagExternal},
		TSMs:        TSMs(m.TS),
		Text:        text,
		Position:    -1,
		Content:     map[string]any{"slack": info},
	}
}

// withdrawer answers the id in the participant of a withdrawal: the
// author of the deleted message (Slack's event does not say who deleted it).
func withdrawer(m Message) string {
	if id := CleanID(m.User); id != "" {
		return id
	}
	return "unknown"
}

// Withdrawal is the post that withdraws a Slack message that was deleted
// (SPEC §4.3.1): a post.status with the three tags, no address, and the
// content {text: "withdrawn in Slack", withdraws: <event id>}, from the
// participant slack:<user id of the deleted message's author> (m.User). parley
// does not hide a withdrawn post yet; an agent reads the marker after it.
func Withdrawal(m Message, withdrawn, handle string) Post {
	return Post{
		EventID:     WithdrawID(m.Team, m.Channel, m.DeletedTS, m.TS),
		Kind:        "post.status",
		Role:        "user",
		Source:      SourceBridge,
		Participant: SlackParticipant(handle, withdrawer(m)),
		Identity:    "slack:" + withdrawer(m),
		Tags:        []string{TagBridge, TagSlack, TagExternal},
		TSMs:        TSMs(m.TS),
		Text:        "withdrawn in Slack",
		Position:    -1,
		Content:     map[string]any{"withdraws": withdrawn},
	}
}

// IsReply tells if the message is a reply in a Slack thread.
func IsReply(m Message) bool { return m.ThreadTS != "" && m.ThreadTS != m.TS }

// replyRoot answers the pair of the post that a reply replies to. A
// root that was dropped has no post.
func replyRoot(m Message, pairs PairLookup) (Pair, bool) {
	if !IsReply(m) {
		return Pair{}, false
	}
	p, ok := pairs.Post(m.Channel, m.ThreadTS)
	if !ok || p.Dir == DirDrop {
		return Pair{}, false
	}
	return p, true
}

var (
	reMention = regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^>]*)?>`)
	reSpecial = regexp.MustCompile(`<!([a-z]+)(?:\^[A-Z0-9]+)?(?:\|([^>]*))?>`)
	reChannel = regexp.MustCompile(`<#([A-Z0-9]+)(?:\|([^>]*))?>`)
	reLink    = regexp.MustCompile(`<((?:https?|mailto|tel):[^>|]*)(?:\|([^>]*))?>`)
)

// MentionedUsers answers the user ids that a Slack text mentions, once
// each, in order.
func MentionedUsers(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range reMention.FindAllStringSubmatch(text, -1) {
		if seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		out = append(out, m[1])
	}
	return out
}

// ReplaceMentions writes each user mention of a Slack text as
// "@slack:<user id>": the id, never the display name, so the text an
// agent reads cannot carry a name that a user chose (SPEC §4.3).
func ReplaceMentions(text string) string {
	return reMention.ReplaceAllStringFunc(text, func(s string) string {
		return "@slack:" + CleanID(reMention.FindStringSubmatch(s)[1])
	})
}

// FlattenText turns Slack's message markup into plain text. A mention of
// a user becomes "@slack:<user id>", @here, @channel and
// @everyone stay as words, a channel is "#name", a link is "label (url)",
// and the three escaped characters are restored. The result is text only:
// nothing in it can address anyone (G6); Addresser reads the raw text.
func FlattenText(s string) string {
	s = ReplaceMentions(s)
	s = reSpecial.ReplaceAllStringFunc(s, func(m string) string {
		parts := reSpecial.FindStringSubmatch(m)
		broadcast := parts[1] == "here" || parts[1] == "channel" || parts[1] == "everyone"
		if !broadcast && parts[2] != "" {
			return parts[2] // a user group's label, such as @docs-team
		}
		return "@" + parts[1]
	})
	s = reChannel.ReplaceAllStringFunc(s, func(m string) string {
		parts := reChannel.FindStringSubmatch(m)
		if parts[2] != "" {
			return "#" + parts[2]
		}
		return "#" + parts[1]
	})
	s = reLink.ReplaceAllStringFunc(s, func(m string) string {
		parts := reLink.FindStringSubmatch(m)
		if parts[2] != "" {
			return parts[2] + " (" + parts[1] + ")"
		}
		return parts[1]
	})
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	return strings.ReplaceAll(s, "&amp;", "&")
}

// SlackParticipant is how a Slack person shows in statefs: "slack:" and
// their name (the display name, else the real name, cleaned), else their
// user id. parley then shows them as "slack:dana (slack:U07DANA)": the
// participant, and the identity the bridge writes, "slack:<user id>",
// which tells two people with one name apart. The writer stamp _by stays
// the bridge, which statefs sets and nobody can fake.
//
// The prefix stays on purpose. A bare "dana" could equal a member's
// handle, and parley makes an unaddressed reply to a post the turn of
// whoever has that post's participant handle (repliesToMine): an agent
// answering the Slack Dana would wake the member dana.
func SlackParticipant(handle, userID string) string {
	name := CleanHandle(handle)
	if name == "" || handle == userID {
		return "slack:" + userID
	}
	return "slack:" + name
}
