package slack

// Regression tests for the review of PR #2 (findings 5 and 6). Each one
// failed on d210de1.

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

// syncBuffer is a log buffer the listener and the test share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Finding 5: a socket URL that cannot be dialed is never logged with its
// ticket: not when the endpoint refuses the upgrade, not when nothing
// listens.
func TestDialErrorsHideTheTicket(t *testing.T) {
	// The socket URL is on the API's own host (checkSocketURL); its path
	// refuses the upgrade, or drops the connection.
	for name, socket := range map[string]http.HandlerFunc{
		"refused upgrade": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) },
		"connection dropped": func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/link/") {
					socket(w, r)
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"url":"ws://` + r.Host + `/link/?ticket=SECRET-TICKET-123&app_id=A1"}`))
			}))
			defer api.Close()
			var buf syncBuffer
			l := NewListener(NewClient(ClientConfig{APIURL: api.URL, BotToken: "xoxb-x"}), &sink{}, ListenerConfig{
				AppToken: "xapp-x", Log: slog.New(slog.NewTextHandler(&buf, nil)), MinBackoff: 10 * time.Millisecond,
			})
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			_ = l.Run(ctx)
			out := buf.String()
			if !strings.Contains(out, "connection failed") || !strings.Contains(out, "dial socket") {
				t.Fatalf("no dial failure was logged: %s", out)
			}
			if strings.Contains(out, "SECRET-TICKET") || strings.Contains(out, "app_id=A1") {
				t.Fatalf("the log holds the socket URL's query: %s", out)
			}
		})
	}
}

// Finding 6: a socket that stays open but stops answering is found by a
// ping, reported as not connected, and replaced.
func TestListenerReconnectsWhenTheSocketStopsAnswering(t *testing.T) {
	fs, c := newWorld(t)
	s := &sink{}
	l := NewListener(c, s, ListenerConfig{
		AppToken: "xapp-test", MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
		PingInterval: 20 * time.Millisecond, PingTimeout: 30 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { _ = l.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "hello", l.Connected)
	time.Sleep(100 * time.Millisecond) // pings that are answered keep it up
	if !l.Connected() || fs.Connections() != 1 {
		t.Fatalf("a live socket was dropped: %d connections", fs.Connections())
	}

	fs.Stall(true)
	before := fs.Connections()
	fs.Drop() // the next connection is a dead one
	sawDown := false
	for i := 0; i < 3000 && fs.Connections() < before+2; i++ {
		if fs.Connections() == before+1 && !l.Connected() {
			sawDown = true
		}
		time.Sleep(time.Millisecond)
	}
	if fs.Connections() < before+2 {
		t.Fatalf("the listener kept a socket that answers nothing: %d connections", fs.Connections()-before)
	}
	if !sawDown {
		t.Fatal("the listener said it was connected all through a dead socket")
	}

	fs.Stall(false)
	eventually(t, "a live connection", func() bool { return l.Connected() })
	fs.Say("C1", "U1", "after the stall", "")
	eventually(t, "a message after the stall", func() bool {
		for _, m := range s.all() {
			if m.Text == "after the stall" {
				return true
			}
		}
		return false
	})
}

var _ core.MessageSink = (*sink)(nil)
var _ = fakeslack.New
