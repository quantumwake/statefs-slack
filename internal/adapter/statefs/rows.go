package statefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// errBadRow: a row that is not a post of the bridge's shape.
var errBadRow = errors.New("row does not decode as a post")

// The names of the row fields (parley pkg/event.Event). Only the ones the
// bridge reads or writes are here.
const (
	fEventID     = "event_id"
	fSeq         = "seq"
	fTSMs        = "ts_ms"
	fSource      = "source"
	fKind        = "kind"
	fRole        = "role"
	fIdentity    = "identity"
	fBy          = "_by"
	fParticipant = "participant"
	fSession     = "session_id"
	fTo          = "to"
	fCC          = "cc"
	fThread      = "thread"
	fReplyTo     = "reply_to"
	fTags        = "tags"
	fContent     = "content"
)

// encodePost makes the row of a post. Integers stay integers. The writer
// stamp _by is never written: the member sets it from the ticket, and
// removes whatever a client sent. seq is the caller's, a number that
// grows within one process.
func encodePost(p core.Post, seq int64) types.Record {
	rec := types.Record{
		fEventID: p.EventID,
		fSeq:     seq,
		fTSMs:    p.TSMs,
		fSource:  p.Source,
		fKind:    p.Kind,
	}
	for k, v := range map[string]string{
		fRole: p.Role, fIdentity: p.Identity, fParticipant: p.Participant, fSession: p.Session,
		fTo: p.To, fThread: p.Thread, fReplyTo: p.ReplyTo,
	} {
		if v != "" {
			rec[k] = v
		}
	}
	if len(p.CC) > 0 {
		rec[fCC] = p.CC
	}
	if len(p.Tags) > 0 {
		rec[fTags] = p.Tags
	}

	content := make(map[string]any, len(p.Content)+1)
	for k, v := range p.Content {
		content[k] = v
	}
	if p.Text != "" {
		content["text"] = p.Text
	}
	if len(content) > 0 {
		rec[fContent] = content
	}
	return rec
}

// decodePost reads a row. The member's read path can return a nested
// value as a string that holds JSON, and tags as a string (see labels); both
// are accepted. Numbers in
// content are made int64 or float64, whatever the wire form. A row with
// no event_id or no kind is errBadRow.
func decodePost(rec types.Record) (core.Post, error) {
	id, _ := rec[fEventID].(string)
	kind, _ := rec[fKind].(string)
	if id == "" || kind == "" {
		return core.Post{}, errBadRow
	}

	p := core.Post{
		EventID: id, Kind: kind, Position: -1,
		Role: str(rec[fRole]), Source: str(rec[fSource]), Identity: str(rec[fIdentity]),
		By: str(rec[fBy]), Participant: str(rec[fParticipant]), Session: str(rec[fSession]), To: str(rec[fTo]),
		Thread: str(rec[fThread]), ReplyTo: str(rec[fReplyTo]),
		CC: labels(rec[fCC]), Tags: labels(rec[fTags]),
		TSMs: integer(rec[fTSMs]),
	}

	content := contentOf(rec[fContent])
	if core.IsQuestionKind(kind) && unreadableContent(rec[fContent], content) {
		// Content of a question that cannot be read may have held a needs: the
		// question is never a usual approval (core.ApprovalNeeds). Another post
		// with bad content is a post with no content, as before.
		content = map[string]any{"unreadable": true}
	}
	if text, ok := content["text"].(string); ok {
		p.Text = text
		delete(content, "text")
	}
	if len(content) > 0 {
		p.Content = content
	}
	return p, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// integer reads a number that the client made int64 or float64, or that
// is still a json.Number.
func integer(v any) int64 {
	n, _ := integerOK(v)
	return n
}

// integerOK is integer, and says if v was a number at all.
func integerOK(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case string: // a sealed row gives numbers as text
		i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return i, err == nil
	}
	return 0, false
}

// labels reads a list of strings. The member gives a list as it is while the
// row is in the WAL, and as the text of its JSON (`["approve"]`) when the row
// is in a sealed block. An older form is a string of comma separated labels.
func labels(v any) []string {
	switch l := v.(type) {
	case []string:
		return l
	case []any:
		var out []string
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		var list []any
		if strings.HasPrefix(strings.TrimSpace(l), "[") && json.Unmarshal([]byte(l), &list) == nil {
			return labels(list)
		}
		var out []string
		for _, s := range strings.Split(l, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// contentOf reads the content column: an object, or a string that holds
// one. Anything else is no content.
func contentOf(v any) map[string]any {
	switch c := v.(type) {
	case map[string]any:
		return normalize(c).(map[string]any)
	case string:
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader([]byte(c)))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			return map[string]any{}
		}
		return normalize(m).(map[string]any)
	}
	return map[string]any{}
}

// normalize copies a decoded value, turning every json.Number into int64
// when it is whole, else float64. It does not change its argument.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = normalize(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e)
		}
		return out
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	}
	return v
}

// unreadableContent tells if a content column holds something that is not an
// object and not the text of one. Nothing at all, an empty object and an empty
// text are no content, and are fine.
func unreadableContent(raw any, read map[string]any) bool {
	if len(read) > 0 {
		return false
	}
	switch c := raw.(type) {
	case nil, map[string]any:
		return false
	case string:
		var m map[string]any
		return strings.TrimSpace(c) != "" && json.Unmarshal([]byte(c), &m) != nil
	}
	return true
}
