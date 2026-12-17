package slack

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

var bg = context.Background()

func newWorld(t *testing.T) (*fakeslack.Server, *Client) {
	t.Helper()
	fs := fakeslack.New()
	t.Cleanup(fs.Close)
	fs.AddChannel(fakeslack.Channel{ID: "C1", Name: "general", Member: true})
	fs.AddChannel(fakeslack.Channel{ID: "G1", Name: "secret", Private: true, Member: true})
	return fs, NewClient(ClientConfig{APIURL: fs.URL, BotToken: "xoxb-test"})
}

func TestClientConformance(t *testing.T) {
	coretest.Slack(t, func(t *testing.T) coretest.SlackEnv {
		fs, c := newWorld(t)
		toCore := func(m fakeslack.Message) core.Message {
			return core.Message{Channel: m.Channel, TS: m.TS, ThreadTS: m.ThreadTS, User: m.User, Text: m.Text}
		}
		return coretest.SlackEnv{
			S: c, Public: "C1", Private: "G1",
			AddUser: func(id, handle string) { fs.AddUser(fakeslack.User{ID: id, DisplayName: handle}) },
			Say:     func(ch, user, text string) core.Message { return toCore(fs.Say(ch, user, text, "")) },
			Reply: func(ch, root, user, text string) core.Message {
				return toCore(fs.Say(ch, user, text, root))
			},
			FailPost: func(kind string) {
				if kind == "rate" {
					fs.FailNextPost("rate", 3)
					return
				}
				fs.FailNextPost("msg_too_long", 0)
			},
		}
	})
}

func TestPostSendsBlocksAndPlainText(t *testing.T) {
	fs, c := newWorld(t)
	_, err := c.Post(bg, core.OutMessage{
		Channel: "C1", Username: "reporter", IconEmoji: ":robot_face:",
		Context: "report", Markdown: "**done**", Fallback: "report\ndone",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Post(bg, core.OutMessage{Channel: "C1", ThreadTS: "1.1", Fallback: "plain"}); err != nil {
		t.Fatal(err)
	}
	posted := fs.Posted()
	if len(posted) != 2 {
		t.Fatalf("%+v", posted)
	}
	m := posted[0]
	if m.Username != "reporter" || m.IconEmoji != ":robot_face:" || m.Text != "report\ndone" || len(m.Blocks) != 2 {
		t.Fatalf("%+v", m)
	}
	if b := m.Blocks[1].(map[string]any); b["type"] != "markdown" || b["text"] != "**done**" {
		t.Fatalf("%+v", b)
	}
	if b := m.Blocks[0].(map[string]any); b["type"] != "context" {
		t.Fatalf("%+v", b)
	}
	if posted[1].Blocks != nil || posted[1].ThreadTS != "1.1" {
		t.Fatalf("%+v", posted[1])
	}
	// No context line: one block.
	_, _ = c.Post(bg, core.OutMessage{Channel: "C1", Markdown: "x", Fallback: "x"})
	if got := fs.Posted()[2]; len(got.Blocks) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestUserHandleFallbacks(t *testing.T) {
	fs, c := newWorld(t)
	fs.AddUser(fakeslack.User{ID: "U1", DisplayName: "dana", RealName: "Dana Fox"})
	fs.AddUser(fakeslack.User{ID: "U2", RealName: "Eve Ash"})
	fs.AddUser(fakeslack.User{ID: "U3"})
	for id, want := range map[string]string{"U1": "dana", "U2": "Eve Ash", "U3": "U3"} {
		if got, err := c.UserHandle(bg, id); err != nil || got != want {
			t.Errorf("%s: %q, %v", id, got, err)
		}
	}
}

func TestMessagesCarryTeamPermalinkAndFiles(t *testing.T) {
	fs, c := newWorld(t)
	root := fs.Say("C1", "U1", "root", "")
	fs.Say("C1", "U1", "reply", root.TS)
	fs.Add(fakeslack.Message{Channel: "C1", User: "U1", Subtype: "file_share", Text: "see", Files: []fakeslack.File{{Name: "a.pdf"}}})
	fs.Add(fakeslack.Message{Channel: "C1", User: "U1", Subtype: "thread_broadcast", Text: "both", ThreadTS: root.TS})

	hist, err := c.History(bg, "C1", "", 10)
	if err != nil || len(hist) != 3 {
		t.Fatalf("%+v, %v: top-level messages and a broadcast, no plain reply", hist, err)
	}
	if hist[0].Team != fs.Team() || !strings.HasSuffix(hist[0].Permalink, "/archives/C1/p"+strings.ReplaceAll(root.TS, ".", "")) {
		t.Fatalf("%+v", hist[0])
	}
	if len(hist[1].Files) != 1 || hist[1].Files[0] != "a.pdf" || hist[2].Subtype != "thread_broadcast" {
		t.Fatalf("%+v", hist)
	}
	reps, _ := c.Replies(bg, "C1", root.TS, "", 10)
	if len(reps) != 2 || !strings.Contains(reps[0].Permalink, "?thread_ts="+root.TS+"&cid=C1") {
		t.Fatalf("%+v", reps)
	}
}

func TestHistoryPagesAndCutsToTheOldest(t *testing.T) {
	fs, c := newWorld(t)
	var first string
	for i := 0; i < 250; i++ {
		m := fs.Say("C1", "U1", "m", "")
		if i == 0 {
			first = m.TS
		}
	}
	all, err := c.History(bg, "C1", "", 1000)
	if err != nil || len(all) != 250 || all[0].TS != first {
		t.Fatalf("%d messages, %v", len(all), err)
	}
	some, _ := c.History(bg, "C1", all[9].TS, 5)
	if len(some) != 5 || some[0].TS != all[10].TS {
		t.Fatalf("%+v", some)
	}
}

func TestErrors(t *testing.T) {
	fs, c := newWorld(t)
	if _, err := c.History(bg, "CNO", "", 1); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := c.Replies(bg, "C1", "1.1", "", 1); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a thread that is not there: %v", err)
	}
	if _, err := c.Post(bg, core.OutMessage{Channel: "C1"}); !errors.Is(err, core.ErrRejected) {
		t.Fatalf("a message with no text: %v", err)
	}
	fs.FailNextPost("ratelimited", 0)
	if _, err := c.Post(bg, core.OutMessage{Channel: "C1", Fallback: "x"}); !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	fs.FailNextPost("fatal_error", 0)
	if _, err := c.Post(bg, core.OutMessage{Channel: "C1", Fallback: "x"}); err == nil || errors.Is(err, core.ErrRejected) || !strings.Contains(err.Error(), "fatal_error") {
		t.Fatalf("%v", err)
	}

	bad := NewClient(ClientConfig{APIURL: fs.URL, BotToken: "not-a-token"})
	_, err := bad.Team(bg)
	if err == nil || strings.Contains(err.Error(), "not-a-token") || !strings.Contains(err.Error(), "invalid_auth") {
		t.Fatalf("%v", err)
	}
	for name, fn := range map[string]func() error{
		"BotUser": func() error { _, err := bad.BotUser(bg); return err },
		"History": func() error { _, err := bad.History(bg, "C1", "", 1); return err },
		"Replies": func() error { _, err := bad.Replies(bg, "C1", "1.1", "", 1); return err },
	} {
		if fn() == nil {
			t.Errorf("%s with a bad token", name)
		}
	}
}

func TestTransportErrors(t *testing.T) {
	// HTTP errors, a body that is not JSON, and a closed server.
	status := http.StatusInternalServerError
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	c := NewClient(ClientConfig{APIURL: srv.URL + "/api/", BotToken: "xoxb-secret-token"})
	if _, err := c.Channel(bg, "C1"); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("%v", err)
	}
	status, body = 200, "<html>"
	if _, err := c.Channel(bg, "C1"); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("%v", err)
	}
	status, body = 200, `{"ok":true,"channel":"wrong shape"}`
	if _, err := c.Channel(bg, "C1"); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("%v", err)
	}
	status = 429
	if _, err := c.Channel(bg, "C1"); !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	srv.Close()
	_, err := c.Channel(bg, "C1")
	if err == nil || strings.Contains(err.Error(), "xoxb-secret-token") {
		t.Fatalf("%v", err)
	}
	if scrubbed := scrub(errors.New("boom xoxb-secret-token boom"), "xoxb-secret-token"); strings.Contains(scrubbed.Error(), "secret") {
		t.Fatal("the token is in the error")
	}
	if _, err := c.openConnection(bg, "xapp-1"); err == nil {
		t.Fatal("openConnection on a closed server")
	}
	if err := c.call(bg, "x\x7f", nil, nil, nil); err == nil {
		t.Fatal("a bad method")
	}
}

func TestOpenConnectionErrors(t *testing.T) {
	status, body := 200, `{"ok":false,"error":"invalid_auth"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := NewClient(ClientConfig{APIURL: srv.URL})
	if _, err := c.openConnection(bg, "xapp-1"); err == nil || !strings.Contains(err.Error(), "invalid_auth") {
		t.Fatalf("%v", err)
	}
	status = 429
	if _, err := c.openConnection(bg, "xapp-1"); !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("%v", err)
	}
	status, body = 502, "bad gateway"
	if _, err := c.openConnection(bg, "xapp-1"); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("%v", err)
	}
}

// sink collects the messages the listener hears.
type sink struct {
	mu   sync.Mutex
	msgs []core.Message
}

func (s *sink) Enqueue(m core.Message) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, m)
	return true
}

func (s *sink) all() []core.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]core.Message(nil), s.msgs...)
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("gave up waiting for %s", what)
}

func startListener(t *testing.T, fs *fakeslack.Server, c *Client, s core.MessageSink) *Listener {
	t.Helper()
	l := NewListener(c, s, ListenerConfig{AppToken: "xapp-test", MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { _ = l.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "hello", l.Connected)
	return l
}

func TestListenerHelloEnvelopeAndAck(t *testing.T) {
	fs, c := newWorld(t)
	if _, err := c.Team(bg); err != nil {
		t.Fatal(err)
	}
	s := &sink{}
	startListener(t, fs, c, s)

	root := fs.Say("C1", "U1", "hello <@U2>", "")
	fs.Say("C1", "U1", "in a thread", root.TS)
	fs.Add(fakeslack.Message{Channel: "C1", User: "U1", Subtype: "file_share", Text: "f", Files: []fakeslack.File{{Name: "a.txt"}}})
	eventually(t, "3 messages", func() bool { return len(s.all()) == 3 })
	eventually(t, "3 acks", func() bool { return fs.Acked() == 3 })

	got := s.all()
	if got[0].Text != "hello <@U2>" || got[0].User != "U1" || got[0].Channel != "C1" || got[0].Team != fs.Team() || got[0].TS != root.TS {
		t.Fatalf("%+v", got[0])
	}
	if !strings.Contains(got[0].Permalink, "/archives/C1/p") || got[1].ThreadTS != root.TS || len(got[2].Files) != 1 || got[2].Subtype != "file_share" {
		t.Fatalf("%+v", got)
	}

	// The bot's own messages are events too (with a bot id): the core
	// skips them.
	if _, err := c.Post(bg, core.OutMessage{Channel: "C1", Fallback: "x"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the bot's message", func() bool { return len(s.all()) == 4 })
	if m := s.all()[3]; m.BotID == "" || m.Subtype != "bot_message" {
		t.Fatalf("%+v", m)
	}
}

func TestListenerReconnectsAfterDisconnect(t *testing.T) {
	fs, c := newWorld(t)
	s := &sink{}
	startListener(t, fs, c, s)
	for _, reason := range []string{"refresh_requested", "warning"} {
		before := fs.Connections()
		fs.Disconnect(reason)
		eventually(t, "a new connection after "+reason, func() bool { return fs.Connections() > before })
		eventually(t, "connected again", func() bool { return fs.Connections() > before })
		time.Sleep(50 * time.Millisecond)
		fs.Say("C1", "U1", "after "+reason, "")
		eventually(t, "a message after "+reason, func() bool {
			for _, m := range s.all() {
				if m.Text == "after "+reason {
					return true
				}
			}
			return false
		})
	}
}

func TestListenerReconnectsAfterTheConnectionDrops(t *testing.T) {
	fs, c := newWorld(t)
	s := &sink{}
	l := startListener(t, fs, c, s)
	// Slack's side closes without a disconnect envelope.
	before := fs.Connections()
	fs.Drop()
	eventually(t, "a new connection", func() bool { return fs.Connections() > before && l.Connected() })
}

func TestListenerBacksOffWhenSlackRefuses(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_auth"}`))
	}))
	defer srv.Close()
	c := NewClient(ClientConfig{APIURL: srv.URL})
	l := NewListener(c, &sink{}, ListenerConfig{AppToken: "xapp-bad", MinBackoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	ctx, cancel := context.WithTimeout(bg, 300*time.Millisecond)
	defer cancel()
	if err := l.Run(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls < 3 || calls > 60 || l.Connected() {
		t.Fatalf("%d attempts", calls)
	}
}

func TestListenerIgnoresOtherEvents(t *testing.T) {
	s := &sink{}
	l := NewListener(NewClient(ClientConfig{}), s, ListenerConfig{})
	l.handle([]byte(`not json`), "T")
	l.handle([]byte(`{"team_id":"T","event":{"type":"reaction_added"}}`), "T")
	l.handle([]byte(`{"team_id":"T","event":{"type":"message","channel":"C","ts":"1.1","user":"U","text":"x"}}`), "T")
	l.handle([]byte(`{"event":{"type":"message","channel":"C","ts":"1.2","user":"U","text":"no team"}}`), "T")
	if got := s.all(); len(got) != 1 || got[0].Team != "T" {
		t.Fatalf("%+v", got)
	}
}

func TestChannelReportsPendingShare(t *testing.T) {
	fs, c := newWorld(t)
	fs.AddChannel(fakeslack.Channel{ID: "CP", Name: "pending", Member: true, PendingExt: true})
	ch, err := c.Channel(bg, "CP")
	if err != nil || !ch.PendingExtShared || ch.ExtShared {
		t.Fatalf("%+v, %v", ch, err)
	}
	if err := core.LinkableChannel(ch); !errors.Is(err, core.ErrSharedChannel) {
		t.Fatalf("%v", err)
	}
}

func TestListenerHearsADelete(t *testing.T) {
	fs, c := newWorld(t)
	_, _ = c.Team(bg)
	s := &sink{}
	startListener(t, fs, c, s)
	m := fs.Say("C1", "U07DANA", "oops", "")
	eventually(t, "the message", func() bool { return len(s.all()) == 1 })
	fs.Delete("C1", m.TS)
	fs.Delete("C1", "9.9") // nothing to delete: no event
	eventually(t, "the delete", func() bool { return len(s.all()) == 2 })
	d := s.all()[1]
	if d.Subtype != "message_deleted" || d.DeletedTS != m.TS || d.User != "U07DANA" || d.TS == m.TS || d.Channel != "C1" {
		t.Fatalf("%+v", d)
	}
	if got := fs.Messages("C1"); len(got) != 0 {
		t.Fatalf("the message is still there: %+v", got)
	}
}
