package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// ListenerConfig configures Listener.
type ListenerConfig struct {
	// AppToken is the xapp- token with connections:write. Never logged.
	AppToken string
	Log      *slog.Logger
	// MinBackoff and MaxBackoff bound the wait after a failed connection
	// (defaults 1 second and 30 seconds).
	MinBackoff, MaxBackoff time.Duration
	// PingInterval is how often the listener pings Slack, and PingTimeout
	// how long it waits for the pong (defaults 30 and 10 seconds). A
	// missed pong ends the connection: the listener reports itself not
	// connected and connects again.
	PingInterval, PingTimeout time.Duration
	// StopOnRevoked makes Run stop with core.ErrAuthRevoked when Slack no
	// longer accepts the app-level token, or sends app_uninstalled or
	// tokens_revoked (the gateway's worker sets it; v1 keeps trying).
	StopOnRevoked bool
	// Desk does the commands, the forms and the clicks of people. nil: a
	// command is answered with a text that says so, and a click does nothing.
	Desk Desk
}

// Listener is the Socket Mode listener: a driving adapter. It opens a
// connection, acks every event at once, turns a message event into a
// core.Message and gives it to the Sink. It gives a command, a form or a
// click to the Desk, and the ack holds the answer. It reconnects when Slack
// disconnects it (refresh_requested is routine) or the connection drops.
type Listener struct {
	c    *Client
	sink core.MessageSink
	cfg  ListenerConfig

	connected atomic.Bool
	revoked   atomic.Value // string: the event that said the tokens are gone
}

// NewListener builds a Listener on a Client (for the API URL and the
// workspace's URL) and a core.MessageSink.
func NewListener(c *Client, sink core.MessageSink, cfg ListenerConfig) *Listener {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = time.Second
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 30 * time.Second
	}
	if cfg.PingInterval <= 0 {
		cfg.PingInterval = 30 * time.Second
	}
	if cfg.PingTimeout <= 0 {
		cfg.PingTimeout = 10 * time.Second
	}
	return &Listener{c: c, sink: sink, cfg: cfg}
}

// Connected tells if a Socket Mode connection is up: it got hello, and
// Slack answered the last ping.
func (l *Listener) Connected() bool { return l.connected.Load() }

// Run keeps a connection up until ctx ends. It answers ctx.Err().
func (l *Listener) Run(ctx context.Context) error {
	wait := l.cfg.MinBackoff
	for ctx.Err() == nil {
		started := time.Now()
		reason, err := l.session(ctx)
		l.connected.Store(false)
		if ctx.Err() != nil {
			break
		}
		if l.cfg.StopOnRevoked && errors.Is(err, core.ErrAuthRevoked) {
			return err
		}
		switch {
		case err == nil && reason == "refresh_requested":
			// Slack asks for a new connection from time to time: no wait.
			l.cfg.Log.Info("socket mode: refresh requested, reconnecting")
			wait = l.cfg.MinBackoff
			continue
		case err == nil:
			l.cfg.Log.Info("socket mode: disconnected", "reason", reason)
		default:
			l.cfg.Log.Warn("socket mode: connection failed", "err", err)
		}
		if time.Since(started) > 30*time.Second {
			wait = l.cfg.MinBackoff // it ran for a while: start again
		}
		if err := (core.SystemClock{}).Sleep(ctx, wait); err != nil {
			break
		}
		wait = min(wait*2, l.cfg.MaxBackoff)
	}
	return ctx.Err()
}

// envelope is a Socket Mode frame.
type envelope struct {
	Type       string          `json:"type"`
	EnvelopeID string          `json:"envelope_id"`
	Reason     string          `json:"reason"`
	Payload    json.RawMessage `json:"payload"`
	// Answers tells that the ack may hold an answer for the person.
	Answers bool `json:"accepts_response_payload"`
}

// session runs one connection until it ends. It answers the reason of a
// disconnect envelope, or an error.
func (l *Listener) session(ctx context.Context) (reason string, err error) {
	// The workspace of the bot token (auth.test, asked once): an event of
	// another workspace is not this bridge's (SPEC-0002 §7).
	team, err := l.c.Team(ctx)
	if err != nil {
		return "", fmt.Errorf("socket mode: ask Slack who the bot is: %w", err)
	}
	wsURL, err := l.c.openConnection(ctx, l.cfg.AppToken)
	if err != nil {
		return "", err
	}
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		// The URL's query is a ticket: it is never logged.
		return "", fmt.Errorf("dial socket: %w", scrubQuery(err))
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4 << 20)

	dead := make(chan struct{})
	stopPing := l.keepAlive(ctx, conn, dead)
	defer stopPing()

	// What people do is done beside the read loop. Each ends within
	// answerIn, and the connection stays open for its answer.
	var people sync.WaitGroup
	defer people.Wait()
	places := make(chan struct{}, maxAnswers)

	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			select {
			case <-dead:
				return "", fmt.Errorf("socket: no pong within %s", l.cfg.PingTimeout)
			default:
			}
			if ctx.Err() != nil {
				return "", nil
			}
			return "", err
		}
		var env envelope
		if json.Unmarshal(b, &env) != nil {
			continue
		}
		switch env.Type {
		case "hello":
			l.connected.Store(true)
		case "disconnect":
			people.Wait()
			_ = conn.Close(websocket.StatusNormalClosure, "bye")
			return env.Reason, nil
		default:
			if env.EnvelopeID == "" {
				continue
			}
			if env.Type == envCommand || env.Type == envInteractive {
				select {
				case places <- struct{}{}:
					people.Go(func() {
						defer func() { <-places }()
						l.answer(ctx, conn, env, team)
					})
				default: // too many at once: refuse, and keep no queue
					l.ack(ctx, conn, env, busy(env.Type))
				}
				continue
			}
			// Ack first: Slack resends an envelope that is not acked in 3 s.
			ack, _ := json.Marshal(map[string]string{"envelope_id": env.EnvelopeID})
			if err := conn.Write(ctx, websocket.MessageText, ack); err != nil {
				return "", err
			}
			if env.Type == "events_api" {
				l.handle(env.Payload, team)
				if what, _ := l.revoked.Load().(string); what != "" && l.cfg.StopOnRevoked {
					return "", fmt.Errorf("socket mode: %s: %w", what, core.ErrAuthRevoked)
				}
			}
		}
	}
}

// keepAlive pings Slack every PingInterval while the connection runs. A
// ping that gets no pong within PingTimeout marks the listener not
// connected, closes dead and closes the connection, so the read loop
// ends and Run connects again. It answers a function that stops it.
func (l *Listener) keepAlive(ctx context.Context, conn *websocket.Conn, dead chan struct{}) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(l.cfg.PingInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			pctx, pcancel := context.WithTimeout(ctx, l.cfg.PingTimeout)
			err := conn.Ping(pctx)
			pcancel()
			if err == nil || ctx.Err() != nil {
				continue
			}
			l.connected.Store(false)
			close(dead)
			_ = conn.CloseNow()
			return
		}
	}()
	return func() { cancel(); <-done }
}

// handle gives the message of an events API payload to the sink. An event
// of a workspace other than team is dropped, and logged.
func (l *Listener) handle(payload json.RawMessage, team string) {
	ev, ok := l.c.ParseEvent(payload)
	if !ok {
		return
	}
	if ev.Team != team {
		l.cfg.Log.Warn("socket mode: an event of another workspace was dropped", "team", ev.Team, "want", team, "type", ev.Type)
		return
	}
	switch {
	case ev.Revoked:
		l.revoked.Store(ev.Type)
	case ev.Message != nil:
		l.sink.Enqueue(*ev.Message)
	}
}
