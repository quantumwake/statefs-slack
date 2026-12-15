package slack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
	"github.com/quantumwake/statefs-slack/test/fakeslack"
)

func TestCheckerConformance(t *testing.T) {
	coretest.SlackCheck(t, func(t *testing.T) coretest.SlackCheckEnv {
		fs := fakeslack.New()
		t.Cleanup(fs.Close)
		fs.SetTeam("T0ACME", "Acme")
		fs.AddChannel(fakeslack.Channel{ID: "C1", Name: "general", Member: true})
		fs.AddChannel(fakeslack.Channel{ID: "C2", Name: "random"})
		fs.AddChannel(fakeslack.Channel{ID: "G1", Name: "secret", Private: true, Member: true})
		fs.AddChannel(fakeslack.Channel{ID: "C9", Name: "old", Archived: true, Member: true})
		return coretest.SlackCheckEnv{
			C: NewChecker(CheckerConfig{APIURL: fs.URL}), Bot: "xoxb-acme-1", App: "xapp-acme-1",
			Team:      core.TeamInfo{TeamID: "T0ACME", TeamName: "Acme", BotUserID: "U0BOT"},
			Public:    []core.Channel{{ID: "C1", Name: "general", Member: true}, {ID: "C2", Name: "random"}},
			SocketOff: func() { fs.SetSocketMode(false) },
		}
	})
}

func TestCheckerPagesAndFailures(t *testing.T) {
	fs := fakeslack.New()
	defer fs.Close()
	for i := range 450 {
		fs.AddChannel(fakeslack.Channel{ID: fmt.Sprintf("C%04d", i), Name: fmt.Sprintf("c%d", i), Member: i%2 == 0})
	}
	k := NewChecker(CheckerConfig{APIURL: fs.URL})
	got, err := k.PublicChannels(bg, "xoxb-1")
	if err != nil || len(got) != 450 {
		t.Fatalf("PublicChannels = %d channels, %v; want 450 across pages", len(got), err)
	}
	fs.RevokeBot()
	if _, err := k.Check(bg, "xoxb-1", "xapp-1"); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("Check with a revoked bot token = %v, want ErrTokenInvalid", err)
	}
	if _, err := k.PublicChannels(bg, "xoxb-1"); !errors.Is(err, core.ErrTokenInvalid) {
		t.Fatalf("PublicChannels with a revoked token = %v, want ErrTokenInvalid", err)
	}

	// Slack that is down, or that answers in a way nobody expects.
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer down.Close()
	k = NewChecker(CheckerConfig{APIURL: down.URL})
	if _, err := k.Check(bg, "xoxb-1", "xapp-1"); err == nil || errors.Is(err, core.ErrTokenInvalid) || errors.Is(err, core.ErrSocketModeOff) {
		t.Fatalf("Check against a Slack that is down = %v", err)
	}
	if _, err := k.PublicChannels(bg, "xoxb-1"); err == nil {
		t.Fatal("PublicChannels against a Slack that is down worked")
	}

	// Socket Mode answers with an HTTP error only on the second call.
	half := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "auth.test") {
			_, _ = w.Write([]byte(`{"ok":true,"team_id":"T","team":"t","user_id":"U"}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer half.Close()
	if _, err := NewChecker(CheckerConfig{APIURL: half.URL}).Check(bg, "xoxb-1", "xapp-1"); err == nil || errors.Is(err, core.ErrSocketModeOff) {
		t.Fatalf("an unreadable answer is not Socket Mode off: %v", err)
	}
}

func TestListenerStopsWhenTheTokenIsRevoked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":false,"error":"token_revoked"}`))
	}))
	defer srv.Close()
	l := NewListener(NewClient(ClientConfig{APIURL: srv.URL}), &sink{}, ListenerConfig{AppToken: "xapp-x", StopOnRevoked: true, MinBackoff: time.Millisecond})
	ctx, cancel := context.WithTimeout(bg, 5*time.Second)
	defer cancel()
	if err := l.Run(ctx); !errors.Is(err, core.ErrAuthRevoked) {
		t.Fatalf("Run = %v, want ErrAuthRevoked", err)
	}
}

func TestListenerStopsOnUninstall(t *testing.T) {
	for _, event := range []string{"app_uninstalled", "tokens_revoked"} {
		t.Run(event, func(t *testing.T) {
			fs, c := newWorld(t)
			l := NewListener(c, &sink{}, ListenerConfig{AppToken: "xapp-test", StopOnRevoked: true, MinBackoff: 10 * time.Millisecond})
			ctx, cancel := context.WithTimeout(bg, 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- l.Run(ctx) }()
			eventually(t, "hello", l.Connected)
			fs.Lifecycle(event)
			select {
			case err := <-done:
				if !errors.Is(err, core.ErrAuthRevoked) || !strings.Contains(err.Error(), event) {
					t.Fatalf("Run = %v, want ErrAuthRevoked naming %s", err, event)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the listener did not stop")
			}
		})
	}
}

func TestListenerKeepsGoingOnUninstallWhenNotAsked(t *testing.T) {
	fs, c := newWorld(t)
	l := startListener(t, fs, c, &sink{})
	fs.Uninstall()
	time.Sleep(200 * time.Millisecond)
	if !l.Connected() {
		t.Fatal("v1's listener stopped on app_uninstalled")
	}
}
