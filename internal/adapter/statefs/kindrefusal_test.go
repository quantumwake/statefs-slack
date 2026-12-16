package statefs

import (
	"errors"
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// The text is what the statefs client makes of the member's answer (the code
// comes first, because the client keeps 256 bytes of the body).
func TestKindRefusal(t *testing.T) {
	for text, refused := range map[string]bool{
		`append x: HTTP 403: {"code":"kind_not_allowed","error":"record 0: the kind is not in the ticket; nothing was stored","kind":"post.instruct","row":0}`: true,
		`append x: HTTP 403: {"error":"this namespace is cordoned"}`:                                                                                           false,
		`append x: HTTP 503: {"code":"kind_not_allowed"}`:                                                                                                      false,
		`append x: HTTP 403: {"error":"the code kind_not_allowed here"}`:                                                                                       false,
	} {
		in := errors.New(text)
		out := kindRefusal(in)
		if errors.Is(out, core.ErrKindNotAllowed) != refused || !errors.Is(out, in) {
			t.Errorf("%s: %v", text, out)
		}
	}
}

// The same answer through a real append: only the kind refusal is one that
// the caller must not try again.
func TestAppendSaysThatTheKindIsNotAllowed(t *testing.T) {
	f := newFakeStatefs(t)
	id := f.add("talk")
	c := NewConversations(f.client(), ConversationsConfig{})
	for says, want := range map[string]bool{`{"code":"kind_not_allowed","error":"record 0"}`: true, "": false} {
		f.mu.Lock()
		f.appendEr, f.appendSays = 403, says
		f.mu.Unlock()
		if _, err := c.Append(bg, id, []core.Post{bridge("E", "x", nil)}); err == nil || errors.Is(err, core.ErrKindNotAllowed) != want {
			t.Errorf("%q: Append = %v", says, err)
		}
	}
}
