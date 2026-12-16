package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

// deskFake is a Desk that answers what the test sets.
type deskFake struct {
	command func(ctx context.Context, c core.SlackCommand) (string, error)
	click   func(payload []byte) (bool, error)
	ask     func(payload []byte) (string, string, error)
}

func (d deskFake) Command(ctx context.Context, c core.SlackCommand) (string, error) {
	return d.command(ctx, c)
}
func (d deskFake) Click(_ context.Context, b []byte) (bool, error) {
	if d.click == nil {
		return false, nil
	}
	return d.click(b)
}
func (d deskFake) SendAsk(_ context.Context, b []byte) (string, string, error) { return d.ask(b) }

// onSocket runs a listener with a desk on a fake Slack.
func onSocket(t *testing.T, desk Desk) (*fakeslack.Server, *safeBuffer) {
	t.Helper()
	fs, c := newWorld(t)
	logs := &safeBuffer{}
	l := NewListener(c, &sinkFake{}, ListenerConfig{AppToken: "xapp-1", Desk: desk, Log: slog.New(slog.NewTextHandler(logs, nil)), MinBackoff: time.Millisecond})
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	for range 500 {
		if l.Connected() {
			return fs, logs
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the listener did not connect")
	return nil, nil
}

type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type sinkFake struct{}

func (*sinkFake) Enqueue(core.Message) bool { return true }

const soon = 5 * time.Second

func TestACommandIsAnsweredInTheAck(t *testing.T) {
	var got core.SlackCommand
	fs, logs := onSocket(t, deskFake{command: func(_ context.Context, c core.SlackCommand) (string, error) {
		got = c
		switch c.Text {
		case "form":
			return "", nil
		case "fail":
			return "", errors.New("down")
		case "panic":
			panic("a bug")
		}
		return "hello", nil
	}})
	for text, want := range map[string]string{"help": `"hello"`, "fail": tryAgain, "panic": tryAgain, "form": ""} {
		answer, ok := fs.Envelope("slash_commands", fs.CommandPayload("C1", "U1", text), soon)
		if !ok || (want == "") != (answer == "") || !strings.Contains(answer, want) || (want != "" && !strings.Contains(answer, `"response_type":"ephemeral"`)) {
			t.Fatalf("%s: %q, acked %v", text, answer, ok)
		}
		if got.Team != "T0FAKE" || got.Channel != "C1" || got.User != "U1" || got.Text != text || got.Trigger == "" || !strings.Contains(got.ReplyURL, "/commands/U1") {
			t.Fatalf("the desk got %+v", got)
		}
	}
	if s := logs.String(); strings.Contains(s, got.ReplyURL) || strings.Contains(s, got.Trigger) {
		t.Fatalf("the log holds the response address or the trigger: %s", s)
	}
}

func TestAFormAndAClickAreAnsweredInTheAck(t *testing.T) {
	form := func(id string) any {
		return map[string]any{"type": "view_submission", "team": map[string]any{"id": "T0FAKE"}, "view": map[string]any{"id": id}}
	}
	fs, _ := onSocket(t, deskFake{
		click: func(b []byte) (bool, error) {
			switch {
			case strings.Contains(string(b), "click-ok"):
				return true, nil
			case strings.Contains(string(b), "click-fail"):
				return true, errors.New("down")
			}
			return false, nil
		},
		ask: func(b []byte) (string, string, error) {
			switch {
			case strings.Contains(string(b), "empty"):
				return core.AskFieldText, "Write your question.", nil
			case strings.Contains(string(b), "down"):
				return "", "", errors.New("down")
			case strings.Contains(string(b), "bad"):
				return "", "", fmt.Errorf("%w: no", core.ErrBadInput)
			}
			return "", "", nil
		},
	})
	errorsOf := func(why string) string {
		b, _ := json.Marshal(map[string]any{"response_action": "errors", "errors": map[string]string{"text": why}})
		return string(b)
	}
	for id, want := range map[string]string{"sent": "", "empty": errorsOf("Write your question."), "down": errorsOf(tryAgain), "bad": "", "click-ok": ""} {
		if answer, ok := fs.Envelope("interactive", form(id), soon); !ok || answer != want {
			t.Fatalf("%s: %q, acked %v, want %q", id, answer, ok, want)
		}
	}
	// no ack: Slack shows at the button that the click failed
	if answer, ok := fs.Envelope("interactive", form("click-fail"), 300*time.Millisecond); ok {
		t.Fatalf("a click that was not stored was acked with %q", answer)
	}
}

// What another workspace sends, or a payload that is not readable, does not
// reach the desk.
func TestAnEnvelopeOfAnotherWorkspaceIsDropped(t *testing.T) {
	desk := deskFake{
		command: func(context.Context, core.SlackCommand) (string, error) { panic("a command") },
		click:   func([]byte) (bool, error) { panic("a click") },
	}
	fs, logs := onSocket(t, desk)
	for name, e := range map[string]struct {
		kind    string
		payload any
	}{
		"command":    {"slash_commands", map[string]string{"team_id": "T9", "user_id": "U1"}},
		"form":       {"interactive", map[string]any{"team": map[string]any{"id": "T9"}}},
		"no team":    {"interactive", map[string]any{"team_id": "T0FAKE"}},
		"unreadable": {"slash_commands", "text"},
	} {
		if answer, ok := fs.Envelope(e.kind, e.payload, soon); !ok || answer != "" {
			t.Fatalf("%s: %q, acked %v", name, answer, ok)
		}
	}
	if s := logs.String(); strings.Contains(s, "panicked") || strings.Count(s, "another workspace") != 3 {
		t.Fatalf("log: %s", s)
	}
}

func TestACommandWithNoDesk(t *testing.T) {
	fs, _ := onSocket(t, nil)
	if answer, ok := fs.Envelope("slash_commands", fs.CommandPayload("C1", "U1", "ask"), soon); !ok || !strings.Contains(answer, "not set up") {
		t.Fatalf("a command: %q, acked %v", answer, ok)
	}
	click := map[string]any{"team": map[string]any{"id": "T0FAKE"}}
	if answer, ok := fs.Envelope("interactive", click, soon); !ok || answer != "" {
		t.Fatalf("a click: %q, acked %v", answer, ok)
	}
}

// Work for a person does not stop the events, more than maxAnswers at one
// time is refused, and a refresh of the connection waits for the answers.
func TestSlowWorkForPeople(t *testing.T) {
	started, finish := make(chan struct{}, maxAnswers), make(chan struct{})
	fs, _ := onSocket(t, deskFake{command: func(ctx context.Context, _ core.SlackCommand) (string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the work has no deadline")
		}
		started <- struct{}{}
		<-finish
		return "done", nil
	}})
	answers := make(chan string, maxAnswers)
	for range maxAnswers {
		go func() {
			a, _ := fs.Envelope("slash_commands", fs.CommandPayload("C1", "U1", "x"), soon)
			answers <- a
		}()
	}
	for range maxAnswers {
		<-started
	}
	if a, ok := fs.Envelope("slash_commands", fs.CommandPayload("C1", "U1", "x"), soon); !ok || !strings.Contains(a, tryAgain) {
		t.Fatalf("one too many: %q, acked %v", a, ok)
	}
	if a, ok := fs.Envelope("interactive", map[string]any{}, soon); !ok || !strings.Contains(a, "errors") {
		t.Fatalf("a form too many: %q, acked %v", a, ok)
	}
	acked := fs.Acked()
	fs.Say("C1", "U1", "still heard", "")
	for range 500 {
		if fs.Acked() > acked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fs.Acked() == acked {
		t.Fatal("an event is not acked while people wait")
	}
	close(finish)
	for range maxAnswers {
		if a := <-answers; !strings.Contains(a, "done") {
			t.Fatalf("an answer is %q", a)
		}
	}
}

func TestCommandsTellsTheScope(t *testing.T) {
	fs, c := newWorld(t)
	if c.Commands() {
		t.Fatal("true before Slack answered")
	}
	for _, s := range []struct {
		scopes []string
		want   bool
	}{{[]string{"chat:write"}, false}, {[]string{"chat:write", " commands"}, true}, {nil, true}, {[]string{"chat:write"}, false}} {
		fs.SetScopes(s.scopes...)
		if _, err := c.Channel(bg, "C1"); err != nil {
			t.Fatal(err)
		}
		if c.Commands() != s.want {
			t.Fatalf("with %q: %v", s.scopes, c.Commands())
		}
	}
}
